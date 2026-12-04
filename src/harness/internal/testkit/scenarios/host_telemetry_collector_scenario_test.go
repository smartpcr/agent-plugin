//go:build scenario

package scenarios

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// host11Seq finds the seq attribute of each record in the collector's file
// exporter output (OTLP/JSON; an int64 value is written as a string).
var host11Seq = regexp.MustCompile(`"key":"seq","value":\{"intValue":"?(\d+)`)

// TestExporterStopsAtTheSwitch is the DH-E-HOST-11 scenario
// (docs/harness/areas/host-telemetry.md; DH-D-HOST-5; tech-spec sec. 4.5: run in
// DH-S-39, step 39.2): the OTLP log exporter delivers to a real collector,
// reports each batch, and stops at the off-switch.
//
// Given the testhook build (dshBinary "testhook"), a fresh home, a stock
// OpenTelemetry Collector with an OTLP/HTTP receiver and a file exporter, and
// the test-only sender host.testkit-sender (builtin/testhook_sender.go)
// under a telemetry permit, which emits numbered records on request and logs
// every OnBatch outcome, sending through a loopback relay (host11Relay) that
// forwards to the collector and records every request reaching its boundary,
// When (1) the kind is on and 1,000 records are emitted; (2) the collector is
// stopped, 100 more are emitted and it is started again; (3) the relay holds
// every request, 50 records are emitted and their request is held in flight,
// 200 more queue behind it, and the layer is saved with sharing.off true,
// Then (1) the collector's file holds records 1..1000 and the sender logged
// delivered for exact, contiguous, non-overlapping ranges covering them; (2) the
// 100 are logged failed, none delivered, and the file holds none of them; (3)
// the permit is withdrawn, the held request's client ends it after the switch
// and exactly its batch is logged cancelled, a record emitted afterwards is
// refused, and after host11Quiet: no request reached the relay after the
// switch or beside the held one, every record has exactly one outcome
// (1..1000 delivered, 1001..1100 failed, the rest cancelled) with none
// delivered after the withdrawal, and the collector's file holds exactly the
// records it held at the switch.
// Cleanup: the collector ends as the preflight found it, running and answering
// (host11Restore starts it again if the run left it down, for example after a
// failure between stopping and starting it); its file is kept, because it holds
// the operator's earlier content and every run reads only past the offset it
// recorded at the start; the home is a temp directory.
//
// Inputs: DSH_SCENARIO_HOST11_ENDPOINT, the collector's OTLP/HTTP logs URL
// (plain http on loopback, or https); DSH_SCENARIO_HOST11_FILE, its file
// exporter's output; DSH_SCENARIO_HOST11_COLLECTOR_STOP and _START, commands
// stopping and starting it; DSH_SCENARIO_HOST11_LAYER, a layer over {endpoint},
// {origin}, {dir} and {off} mounting host.otlplog, host.sharing (off {off},
// telemetry enabled with endpoint {origin}) and host.testkit-sender (dir
// {dir}, endpoint {endpoint}), where {endpoint} and {origin} are the relay's
// loopback URL and origin; DSH_SCENARIO_HOST11_ARGS, the ";"-separated
// arguments that run a host until stopped (for example "web;--no-open;--port;0")
// under a profile that reloads its layers.
//
//dsh:scenario DH-E-HOST-11
func TestExporterStopsAtTheSwitch(t *testing.T) {
	endpoint := need(t, "DSH_SCENARIO_HOST11_ENDPOINT", "the collector's OTLP/HTTP logs URL")
	file := need(t, "DSH_SCENARIO_HOST11_FILE", "the collector's file exporter output")
	stopC := need(t, "DSH_SCENARIO_HOST11_COLLECTOR_STOP", "command stopping the collector")
	startC := need(t, "DSH_SCENARIO_HOST11_COLLECTOR_START", "command starting the collector")
	layerT := need(t, "DSH_SCENARIO_HOST11_LAYER", "a layer over {endpoint}, {origin}, {dir} and {off} mounting host.otlplog, host.sharing and the test sender")
	args := needList(t, "DSH_SCENARIO_HOST11_ARGS", "arguments running a host until stopped, ';'-separated")
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme == "" || u.Host == "" {
		t.Fatalf("DSH_SCENARIO_HOST11_ENDPOINT %q is not an absolute URL: %v", endpoint, err)
	}
	if err := host11Post(endpoint); err != nil {
		t.Fatalf("preflight: the collector refused an empty batch: %v", err)
	}
	host11Restore(t, endpoint, startC)
	offset := host11Size(t, file)

	bin := dshBinary(t, "testhook")
	dir, home := t.TempDir(), filepath.Join(t.TempDir(), "home")
	r := newHost11Relay(t, endpoint)
	vars := map[string]string{"endpoint": r.url + u.RequestURI(), "origin": r.url, "dir": dir, "off": "false"}
	layer := writeLayer(t, expand(layerT, vars))
	h := startDsh(t, []string{"DSH_HOME=" + home}, bin, append([]string{"--home", home, "--layer", layer}, args...)...)
	s := &host11Sender{t: t, h: h, dir: dir}
	s.waitLog("the sender's ready line", time.Minute, func(l host11Log) bool { return l.has("ready") })

	// (1)
	s.request(1000)
	s.waitLog("delivered for 1..1000", 2*time.Minute, func(l host11Log) bool { return l.covered("delivered", 1, 1000) })
	s.contiguous()
	s.waitFile("records 1..1000 in the collector's file", file, offset, 2*time.Minute, func(seqs map[uint64]int) bool {
		for n := uint64(1); n <= 1000; n++ {
			if seqs[n] == 0 {
				return false
			}
		}
		return true
	})

	// (2)
	mustShell(t, stopC)
	s.request(100)
	s.waitLog("failed for 1001..1100", 5*time.Minute, func(l host11Log) bool { return l.covered("failed", 1001, 1100) })
	mustShell(t, startC)
	if !pollUntil(time.Minute, time.Second, func() bool { return host11Post(endpoint) == nil }) {
		t.Fatalf("the collector did not answer within a minute of %q", startC)
	}
	for _, o := range s.log().outcomes("delivered") {
		if o.last >= 1001 && o.first <= 1100 {
			t.Errorf("records %d..%d sent while the collector was down are logged delivered", o.first, o.last)
		}
	}

	// (3) The relay holds every request from here on, so the request in flight
	// at the switch is one the run controls and knows by its records.
	boundary := host11Seqs(t, file, offset)
	for n := range boundary {
		if n > 1000 {
			t.Errorf("record %d reached the collector's file, but only 1..1000 were delivered", n)
		}
	}
	mark := r.holdAll()
	s.request(50)
	held := r.waitHeld(t, mark, time.Minute)
	if held.records == 0 || held.first != 1101 || held.last < held.first {
		t.Fatalf("the held request carries %d records %d..%d; want a range starting at 1101", held.records, held.first, held.last)
	}
	s.waitLog("records 1101..1150 emitted", time.Minute, func(l host11Log) bool { return l.emittedThrough() >= 1150 })
	s.request(200)
	s.waitLog("records 1151..1350 queued behind the held request", time.Minute, func(l host11Log) bool { return l.emittedThrough() >= 1350 })
	vars["off"] = "true"
	switchAt := time.Now()
	saveLikeAnEditor(t, layer, expand(layerT, vars))
	s.waitLog("the permit withdrawn by the switch", time.Minute, func(l host11Log) bool { return l.has("withdrawn") })
	ended := r.waitEnded(t, mark, time.Minute)
	if ended.Before(switchAt) {
		t.Errorf("the held request %d..%d ended at %s, before the switch at %s", held.first, held.last, ended.Format(time.RFC3339Nano), switchAt.Format(time.RFC3339Nano))
	}
	s.waitLog(fmt.Sprintf("the held request %d..%d logged cancelled", held.first, held.last), time.Minute, func(l host11Log) bool {
		return l.exact("cancelled", held.first, held.last)
	})
	before := len(s.log().lines("refused"))
	s.request(1)
	s.waitLog("a record emitted after the switch refused", time.Minute, func(l host11Log) bool { return len(l.lines("refused")) > before })

	select {
	case <-h.Process.Exited():
		t.Fatalf("the host ended with exit %d after the switch:\n%s", h.code(), h.output())
	case <-time.After(host11Quiet):
	}
	// Every request that reached the collector's boundary, over the whole run.
	for i, a := range r.all() {
		if a.at.After(switchAt) {
			t.Errorf("records %d..%d reached the collector's boundary %s after the switch", a.first, a.last, a.at.Sub(switchAt))
		}
		if i >= mark && (a.first != held.first || a.last != held.last) {
			t.Errorf("records %d..%d reached the collector's boundary while %d..%d was in flight", a.first, a.last, held.first, held.last)
		}
		if i >= mark && a.forwarded {
			t.Errorf("records %d..%d were forwarded to the collector while the relay held", a.first, a.last)
		}
	}
	final := s.log()
	for _, e := range host11Outcomes(final, final.emittedThrough(), final.at("withdrawn")) {
		t.Error(e)
	}
	after := host11Seqs(t, file, offset)
	for n, c := range after {
		if boundary[n] != c {
			t.Errorf("record %d appears %d times in the collector's file, %d at the switch", n, c, boundary[n])
		}
	}
	for n := range boundary {
		if _, ok := after[n]; !ok {
			t.Errorf("record %d left the collector's file after the switch", n)
		}
	}
	t.Logf("DH-E-HOST-11 outcome log:\n%s", s.raw())
}

// host11Outcomes checks every outcome the sender logged over the run and answers
// what is wrong, nil when nothing is: each
// record 1..last has exactly one, 1..1000 delivered, 1001..1100 failed and the
// rest (the held request and those queued behind it) cancelled; no batch is
// delivered after the withdrawal and no record was renumbered.
func host11Outcomes(l host11Log, last uint64, withdrawnAt int64) []string {
	if withdrawnAt == 0 {
		return []string{"the outcome log has no withdrawn time"}
	}
	var errs []string
	want := func(n uint64) string {
		switch {
		case n <= 1000:
			return "delivered"
		case n <= 1100:
			return "failed"
		}
		return "cancelled"
	}
	got := map[uint64][]string{}
	for _, st := range []string{"delivered", "failed", "dropped", "cancelled"} {
		for _, o := range l.outcomes(st) {
			if st == "delivered" && o.at > withdrawnAt {
				errs = append(errs, fmt.Sprintf("records %d..%d are logged delivered %s after the withdrawal", o.first, o.last, time.Duration(o.at-withdrawnAt)))
			}
			for n := o.first; n <= o.last; n++ {
				got[n] = append(got[n], st)
			}
		}
	}
	var bad []string
	for n := uint64(1); n <= last; n++ {
		if g := got[n]; len(g) != 1 || g[0] != want(n) {
			bad = append(bad, fmt.Sprintf("record %d: %v, want [%s]", n, g, want(n)))
		}
	}
	for n := range got {
		if n > last || n == 0 {
			bad = append(bad, fmt.Sprintf("record %d: an outcome outside the emitted 1..%d", n, last))
		}
	}
	if len(bad) > 0 {
		errs = append(errs, fmt.Sprintf("%d records have the wrong outcomes, first: %s", len(bad), strings.Join(bad[:min(len(bad), 10)], "; ")))
	}
	if m := l.lines("mismatch"); len(m) > 0 {
		errs = append(errs, fmt.Sprintf("the sender logged renumbered records: %v", m))
	}
	return errs
}

// host11Relay stands on loopback between the sender and the real collector, so
// the run sees every request at the collector's boundary with its time and
// records. It forwards each request until holdAll; from then on it forwards
// none, holding each until its client ends it.
type host11Relay struct {
	target string
	url    string
	done   chan struct{}

	mu   sync.Mutex
	hold bool
	got  []*host11Arrival
}

// host11Arrival is one request at the relay. ended is when its client ended a
// held request; zero while it waits.
type host11Arrival struct {
	at, ended   time.Time
	first, last uint64
	records     int
	forwarded   bool
}

func newHost11Relay(t *testing.T, target string) *host11Relay {
	t.Helper()
	r := &host11Relay{target: target, done: make(chan struct{})}
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(r.done) })
	r.url = srv.URL
	return r
}

func (r *host11Relay) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		panic(http.ErrAbortHandler)
	}
	a := &host11Arrival{at: time.Now()}
	plain := body
	if req.Header.Get("Content-Encoding") == "gzip" {
		if zr, err := gzip.NewReader(bytes.NewReader(body)); err == nil {
			plain, _ = io.ReadAll(zr)
		}
	}
	for _, m := range host11Seq.FindAllSubmatch(plain, -1) {
		n, _ := strconv.ParseUint(string(m[1]), 10, 64)
		if a.records == 0 || n < a.first {
			a.first = n
		}
		a.last = max(a.last, n)
		a.records++
	}
	r.mu.Lock()
	hold := r.hold
	r.got = append(r.got, a)
	r.mu.Unlock()
	if hold {
		select {
		case <-req.Context().Done():
		case <-r.done:
		}
		r.mu.Lock()
		a.ended = time.Now()
		r.mu.Unlock()
		return
	}
	fwd, err := http.NewRequestWithContext(req.Context(), http.MethodPost, r.target, bytes.NewReader(body))
	if err != nil {
		panic(http.ErrAbortHandler)
	}
	for _, k := range []string{"Content-Type", "Content-Encoding"} {
		if v := req.Header.Get(k); v != "" {
			fwd.Header.Set(k, v)
		}
	}
	resp, err := http.DefaultClient.Do(fwd)
	if err != nil {
		// The collector is down: the sender sees a broken connection, as it
		// would without the relay.
		panic(http.ErrAbortHandler)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	r.mu.Lock()
	a.forwarded = true
	r.mu.Unlock()
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(data)
}

// holdAll makes the relay hold every later request; it answers how many
// requests arrived before.
func (r *host11Relay) holdAll() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hold = true
	return len(r.got)
}

// all is a copy of every arrival so far, in order.
func (r *host11Relay) all() []host11Arrival {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]host11Arrival, len(r.got))
	for i, a := range r.got {
		out[i] = *a
	}
	return out
}

// waitHeld waits for the first request after mark.
func (r *host11Relay) waitHeld(t *testing.T, mark int, within time.Duration) host11Arrival {
	t.Helper()
	var a host11Arrival
	if !pollUntil(within, 20*time.Millisecond, func() bool {
		all := r.all()
		if len(all) <= mark {
			return false
		}
		a = all[mark]
		return true
	}) {
		t.Fatalf("no request reached the relay within %s of holding", within)
	}
	return a
}

// waitEnded waits for the client to end the first request held after mark.
func (r *host11Relay) waitEnded(t *testing.T, mark int, within time.Duration) time.Time {
	t.Helper()
	var at time.Time
	if !pollUntil(within, 20*time.Millisecond, func() bool {
		at = r.all()[mark].ended
		return !at.IsZero()
	}) {
		t.Fatalf("the held request was still open %s after the switch", within)
	}
	return at
}

// host11Quiet is how long the collector's file must not grow after the switch.
const host11Quiet = 10 * time.Second

// host11Sender drives the test sender through its directory.
type host11Sender struct {
	t   *testing.T
	h   *dshHost
	dir string
}

func (s *host11Sender) request(n int) {
	s.t.Helper()
	if err := os.WriteFile(filepath.Join(s.dir, "emit"), []byte(strconv.Itoa(n)), 0o600); err != nil {
		s.t.Fatal(err)
	}
}

func (s *host11Sender) raw() string {
	data, err := os.ReadFile(filepath.Join(s.dir, "outcomes.log"))
	if err != nil {
		return ""
	}
	return string(data)
}

func (s *host11Sender) log() host11Log { return parseHost11Log(s.raw()) }

// waitLog polls the outcome log until cond holds, failing when the host ends
// first or within passes.
func (s *host11Sender) waitLog(what string, within time.Duration, cond func(host11Log) bool) {
	s.t.Helper()
	deadline := time.Now().Add(within)
	for !cond(s.log()) {
		if time.Now().After(deadline) {
			s.t.Fatalf("no %s within %s; outcome log:\n%s\nhost:\n%s", what, within, s.raw(), s.h.output())
		}
		select {
		case <-s.h.Process.Exited():
			s.t.Fatalf("the host ended with exit %d before %s; outcome log:\n%s\nhost:\n%s", s.h.code(), what, s.raw(), s.h.output())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// waitFile polls the collector's file from offset until cond holds.
func (s *host11Sender) waitFile(what, file string, offset int64, within time.Duration, cond func(map[uint64]int) bool) {
	s.t.Helper()
	if !pollUntil(within, time.Second, func() bool { return cond(host11Seqs(s.t, file, offset)) }) {
		s.t.Fatalf("no %s within %s", what, within)
	}
}

// contiguous checks the delivered batches: each holds exactly last-first+1
// records and no two overlap.
func (s *host11Sender) contiguous() {
	s.t.Helper()
	seen := map[uint64]bool{}
	for _, o := range s.log().outcomes("delivered") {
		if o.last < o.first || o.records != int(o.last-o.first+1) {
			s.t.Errorf("delivered batch %d..%d reports %d records; want an exact contiguous range", o.first, o.last, o.records)
		}
		for n := o.first; n <= o.last; n++ {
			if seen[n] {
				s.t.Errorf("record %d is logged delivered twice", n)
			}
			seen[n] = true
		}
	}
}

// host11Outcome is one OnBatch line: status first last records rejected unixnano.
type host11Outcome struct {
	status      string
	first, last uint64
	records     int
	at          int64
}

type host11Log []string

func parseHost11Log(text string) host11Log {
	var l host11Log
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		if line := strings.TrimSpace(sc.Text()); line != "" {
			l = append(l, line)
		}
	}
	return l
}

func (l host11Log) lines(head string) []string {
	var out []string
	for _, line := range l {
		if f := strings.Fields(line); f[0] == head {
			out = append(out, line)
		}
	}
	return out
}

func (l host11Log) has(head string) bool { return len(l.lines(head)) > 0 }

// emittedThrough is the last record the sender logged emitted, 0 when none.
func (l host11Log) emittedThrough() uint64 {
	var last uint64
	for _, line := range l.lines("emitted") {
		if f := strings.Fields(line); len(f) == 3 {
			n, _ := strconv.ParseUint(f[2], 10, 64)
			last = max(last, n)
		}
	}
	return last
}

// exact reports whether one status outcome is exactly the batch first..last.
func (l host11Log) exact(status string, first, last uint64) bool {
	for _, o := range l.outcomes(status) {
		if o.first == first && o.last == last && o.records == int(last-first+1) {
			return true
		}
	}
	return false
}

// at is the unixnano of the first head line, 0 when there is none.
func (l host11Log) at(head string) int64 {
	for _, line := range l.lines(head) {
		f := strings.Fields(line)
		n, _ := strconv.ParseInt(f[len(f)-1], 10, 64)
		return n
	}
	return 0
}

func (l host11Log) outcomes(status string) []host11Outcome {
	var out []host11Outcome
	for _, line := range l.lines(status) {
		f := strings.Fields(line)
		if len(f) != 6 {
			continue
		}
		first, _ := strconv.ParseUint(f[1], 10, 64)
		last, _ := strconv.ParseUint(f[2], 10, 64)
		records, _ := strconv.Atoi(f[3])
		at, _ := strconv.ParseInt(f[5], 10, 64)
		out = append(out, host11Outcome{status: status, first: first, last: last, records: records, at: at})
	}
	return out
}

// covered reports whether status outcomes cover every record from..to.
func (l host11Log) covered(status string, from, to uint64) bool {
	outs := l.outcomes(status)
	for n := from; n <= to; n++ {
		if !host11In(outs, n) {
			return false
		}
	}
	return true
}

func host11In(outs []host11Outcome, n uint64) bool {
	for _, o := range outs {
		if n >= o.first && n <= o.last {
			return true
		}
	}
	return false
}

// host11Post posts an empty OTLP/JSON logs batch to endpoint; a non-2xx answer
// or a transport error is an error.
func host11Post(endpoint string) error {
	c := &http.Client{Timeout: 10 * time.Second}
	resp, err := c.Post(endpoint, "application/json", bytes.NewReader([]byte(`{"resourceLogs":[]}`)))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("answered %s", resp.Status)
	}
	return nil
}

// host11Restore registers a cleanup returning the collector to the running state
// the preflight required: when it does not answer at endpoint, startC is run and
// the cleanup waits up to cleanupShellWithin for it to answer, failing the test
// when it does not, so a later run's preflight finds it up.
func host11Restore(t *testing.T, endpoint, startC string) {
	t.Helper()
	t.Cleanup(func() {
		if host11Post(endpoint) == nil {
			return
		}
		if h, err := shellTree(t, startC, cleanupShellWithin); err != nil {
			t.Errorf("restarting the collector: %v\n%s%s", err, h.Stdout.String(), h.Stderr.String())
		}
		if !pollUntil(cleanupShellWithin, time.Second, func() bool { return host11Post(endpoint) == nil }) {
			t.Errorf("the collector did not answer within %s of %q; restart it before the next run", cleanupShellWithin, startC)
		}
	})
}

// host11Size is the size of file, 0 when it does not exist yet.
func host11Size(t *testing.T, file string) int64 {
	t.Helper()
	fi, err := os.Stat(file)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatalf("reading the collector's file: %v", err)
	}
	return fi.Size()
}

// host11Seqs counts each seq in file from offset (what this run wrote).
func host11Seqs(t *testing.T, file string, offset int64) map[uint64]int {
	t.Helper()
	data, err := os.ReadFile(file)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatalf("reading the collector's file: %v", err)
	}
	if offset > int64(len(data)) {
		t.Fatalf("the collector's file shrank below %d bytes; it was rotated or rewritten during the run", offset)
	}
	out := map[uint64]int{}
	for _, m := range host11Seq.FindAllSubmatch(data[offset:], -1) {
		n, _ := strconv.ParseUint(string(m[1]), 10, 64)
		out[n]++
	}
	return out
}
