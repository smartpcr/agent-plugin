//go:build scenario

package scenarios

import (
	"bufio"
	"bytes"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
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
// every OnBatch outcome,
// When (1) the kind is on and 1,000 records are emitted; (2) the collector is
// stopped, 100 more are emitted and it is started again; (3) records stream and
// the layer is saved with sharing.off true while batches are in flight,
// Then (1) the collector's file holds records 1..1000 and the sender logged
// delivered for exact, contiguous, non-overlapping ranges covering them; (2) the
// 100 are logged failed, none delivered, and the file holds none of them; (3)
// the permit is withdrawn, a batch is logged cancelled, no batch is logged
// delivered after the withdrawal, a record emitted afterwards is refused, every
// record in the file was logged delivered, and the file does not grow for
// host11Quiet after the withdrawal.
// Cleanup: the collector is stopped and its file removed; the home is a temp
// directory.
//
// Inputs: DSH_SCENARIO_HOST11_ENDPOINT, the collector's OTLP/HTTP logs URL
// (plain http on loopback, or https); DSH_SCENARIO_HOST11_FILE, its file
// exporter's output; DSH_SCENARIO_HOST11_COLLECTOR_STOP and _START, commands
// stopping and starting it; DSH_SCENARIO_HOST11_LAYER, a layer over {endpoint},
// {origin}, {dir} and {off} mounting host.otlplog, host.sharing (off {off},
// telemetry enabled with endpoint {origin}) and host.testkit-sender (dir
// {dir}, endpoint {endpoint}); DSH_SCENARIO_HOST11_ARGS, the ";"-separated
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
	cleanupShell(t, "stopping the collector", stopC, cleanupShellWithin)
	t.Cleanup(func() { _ = os.Remove(file) })
	offset := host11Size(t, file)

	bin := dshBinary(t, "testhook")
	dir, home := t.TempDir(), filepath.Join(t.TempDir(), "home")
	vars := map[string]string{"endpoint": endpoint, "origin": u.Scheme + "://" + u.Host, "dir": dir, "off": "false"}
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

	// (3)
	stream, streamed := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(streamed)
		for {
			select {
			case <-stream:
				return
			case <-time.After(50 * time.Millisecond):
				_ = os.WriteFile(filepath.Join(dir, "emit"), []byte("200"), 0o600)
			}
		}
	}()
	s.waitLog("a batch delivered while streaming", time.Minute, func(l host11Log) bool { return l.covered("delivered", 1101, 1101) })
	vars["off"] = "true"
	saveLikeAnEditor(t, layer, expand(layerT, vars))
	s.waitLog("the permit withdrawn by the switch", time.Minute, func(l host11Log) bool { return l.has("withdrawn") })
	close(stream)
	<-streamed
	s.waitLog("a batch logged cancelled", time.Minute, func(l host11Log) bool { return len(l.outcomes("cancelled")) > 0 })
	withdrawnAt := s.log().at("withdrawn")
	for _, o := range s.log().outcomes("delivered") {
		if o.at > withdrawnAt {
			t.Errorf("records %d..%d are logged delivered %s after the switch", o.first, o.last, time.Duration(o.at-withdrawnAt))
		}
	}
	_ = os.Remove(filepath.Join(dir, "emit"))
	before := len(s.log().lines("refused"))
	s.request(1)
	s.waitLog("a record emitted after the switch refused", time.Minute, func(l host11Log) bool { return len(l.lines("refused")) > before })

	size := host11Size(t, file)
	select {
	case <-h.Process.Exited():
		t.Fatalf("the host ended with exit %d after the switch:\n%s", h.code(), h.output())
	case <-time.After(host11Quiet):
	}
	if now := host11Size(t, file); now != size {
		t.Errorf("the collector's file grew from %d to %d bytes in the %s after the switch", size, now, host11Quiet)
	}
	delivered := s.log().outcomes("delivered")
	for n := range host11Seqs(t, file, offset) {
		if n >= 1001 && n <= 1100 {
			t.Errorf("record %d, sent while the collector was down, reached its file", n)
		}
		if !host11In(delivered, n) {
			t.Errorf("record %d reached the collector's file but no delivered batch holds it", n)
		}
	}
	t.Logf("DH-E-HOST-11 outcome log:\n%s", s.raw())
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
