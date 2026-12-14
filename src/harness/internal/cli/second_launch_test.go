package cli

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/widen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/fsx"
)

// testOpened is the line the testhook opener writes in place of a browser
// (host/launch/testhook.go).
const testOpened = "testkit-opener: opened"

// webHost is a built `dsh web` running on a temp home.
type webHost struct {
	bin, root string
	port      int
	cmd       *exec.Cmd
	stderr    *testkit.Buffer
	done      chan struct{}
}

// webEnv is the process environment of a launch: a display, so the host may open
// a browser, and no SSH session.
func webEnv() []string {
	env := []string{"DISPLAY=:0"}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(strings.ToUpper(kv), "SSH_") && !strings.HasPrefix(kv, "DISPLAY=") {
			env = append(env, kv)
		}
	}
	return env
}

// startWeb builds dsh, writes a web layer with the keyless route and a free fixed
// port, starts `dsh web` and
// waits until it opened its browser: it is ready.
func startWeb(t *testing.T, ctx context.Context) *webHost {
	t.Helper()
	// A short home: the control socket's path is bounded (about 100 bytes), which a
	// home under the test's TempDir exceeds.
	dir, err := os.MkdirTemp("", "dshc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	root := filepath.Join(dir, "home")
	if err := home.Ensure(home.New(root)); err != nil {
		t.Fatal(err)
	}
	port := freePort(t)
	temphome.Layer(t, root, profile.Web,
		"- insert:\n    - id: route\n      name: llm.testkit-route\n      config:\n        id: fake\n        url: \"http://127.0.0.1:1\"\n"+
			"- id: host.listen\n  name: host.listen\n  merge:\n    port: "+strconv.Itoa(port)+"\n")
	return (&webHost{bin: buildTestDsh(t), root: root, port: port}).start(t, ctx)
}

// start runs one more `dsh web` with args on w's home and waits until it opened
// its browser.
func (w *webHost) start(t *testing.T, ctx context.Context, args ...string) *webHost {
	t.Helper()
	w = &webHost{bin: w.bin, root: w.root, port: w.port, stderr: &testkit.Buffer{}, done: make(chan struct{})}
	cmd := exec.CommandContext(ctx, w.bin, append([]string{"--home", w.root, "web"}, args...)...)
	cmd.Env, cmd.Dir, cmd.Stderr = webEnv(), filepath.Dir(w.root), w.stderr
	w.cmd = cmd
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := w.done
	go func() { defer close(done); _ = cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-done })
	for !strings.Contains(w.stderr.String(), testOpened) {
		select {
		case <-w.done:
			t.Fatalf("dsh web exited %d before it was ready:\n%s", w.cmd.ProcessState.ExitCode(), w.stderr)
		case <-ctx.Done():
			t.Fatalf("dsh web never opened its browser:\n%s", w.stderr)
		case <-time.After(20 * time.Millisecond):
		}
	}
	return w
}

// run runs the built dsh on the host's home and returns its status and stderr.
func (w *webHost) run(t *testing.T, ctx context.Context, args ...string) (int, string, string) {
	t.Helper()
	cmd := exec.CommandContext(ctx, w.bin, append([]string{"--home", w.root}, args...)...)
	stdout, stderr := &testkit.Buffer{}, &testkit.Buffer{}
	cmd.Env, cmd.Dir, cmd.Stdout, cmd.Stderr = webEnv(), filepath.Dir(w.root), stdout, stderr
	err := cmd.Run()
	if _, ok := err.(*exec.ExitError); err != nil && !ok {
		t.Fatal(err)
	}
	return cmd.ProcessState.ExitCode(), stdout.String(), stderr.String()
}

func records(t *testing.T, root string) []string {
	t.Helper()
	m, err := filepath.Glob(filepath.Join(home.New(root).Run(), "web-*.json"))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// TC-11b, DH-D-CLI-5: a second `dsh web` on the home of a running one calls
// launch.open on it and exits 0; the running host opened its browser again, and
// the home still holds one host.
//
//dsh:test DH-T-CLI-7
func TestSecondWebReusesTheHost(t *testing.T) {
	buildTestDsh(t) // before the deadline, which bounds the host and not the build shared by the test binary
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	w := startWeb(t, ctx)
	status, _, stderr := w.run(t, ctx, "web")
	pid := strconv.Itoa(w.cmd.Process.Pid)
	if status != output.OK || !strings.Contains(stderr, "dsh web: opened in the browser of the host (process "+pid+")") {
		t.Fatalf("second dsh web exited %d:\n%s", status, stderr)
	}
	if strings.Contains(stderr, "#t=") {
		t.Errorf("the second launch printed a link:\n%s", stderr)
	}
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	deadline := time.After(10 * time.Second)
opened:
	for strings.Count(w.stderr.String(), testOpened) < 2 {
		select {
		case <-deadline:
			break opened
		case <-tick.C:
		}
	}
	if n := strings.Count(w.stderr.String(), testOpened); n != 2 {
		t.Errorf("the running host opened its browser %d times, want 2:\n%s", n, w.stderr)
	}
	if recs := records(t, w.root); len(recs) != 1 {
		t.Errorf("runtime records %v, want one host", recs)
	}
	status, stdout, _ := w.run(t, ctx, "status")
	if status != output.OK || !strings.Contains(stdout, "process "+pid) {
		t.Errorf("dsh status exited %d: %q", status, stdout)
	}
}

var noticeLine = regexp.MustCompile(`did not stop cleanly; report: (\S+);.*--safe`)

// K15 (E2E-G7-05): with a host running and the home's spill/ widened,
// `dsh status` exits 0, listing the host and the spill store as refused with
// spill/not-private, in both output modes.
func TestStatusMarksAWidenedSpillRefused(t *testing.T) {
	buildTestDsh(t) // before the deadline, which bounds the host and not the build shared by the test binary
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	w := startWeb(t, ctx)
	status, stdout, stderr := w.run(t, ctx, "status")
	if status != output.OK || strings.Contains(stdout, "storage\t") {
		t.Fatalf("dsh status on a private home exited %d: %q\n%s", status, stdout, stderr)
	}
	spill := home.New(w.root).Spill()
	if err := os.MkdirAll(spill, 0o700); err != nil {
		t.Fatal(err)
	}
	widen.Dir(t, spill)
	pid := strconv.Itoa(w.cmd.Process.Pid)
	status, stdout, stderr = w.run(t, ctx, "status")
	if status != output.OK || !strings.Contains(stdout, "process "+pid) || !strings.Contains(stdout, "storage\tspill\trefused\tspill/not-private: ") {
		t.Fatalf("dsh status exited %d: %q\n%s", status, stdout, stderr)
	}
	status, stdout, stderr = w.run(t, ctx, "status", "--json")
	var doc struct {
		Hosts   []json.RawMessage
		Storage []struct{ Store, State, Reason string }
	}
	if status != output.OK || json.Unmarshal([]byte(stdout), &doc) != nil || len(doc.Hosts) != 1 ||
		len(doc.Storage) != 1 || doc.Storage[0].Store != "spill" || doc.Storage[0].State != "refused" || doc.Storage[0].Reason != "spill/not-private" {
		t.Fatalf("dsh status --json exited %d: %q\n%s", status, stdout, stderr)
	}
}

// TC-11b, DH-D-CLI-5: a host killed outright (SIGKILL, TerminateProcess) leaves its
// record; `dsh status` then names the crash report written for it and suggests
// --safe, exits 4 as no host runs, and `dsh crash` prints the same report.
//
//dsh:test DH-T-CLI-7
func TestCrashExplainedAtNextStart(t *testing.T) {
	buildTestDsh(t) // before the deadline, which bounds the host and not the build shared by the test binary
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	w := startWeb(t, ctx)
	if err := w.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-w.done
	status, _, stderr := w.run(t, ctx, "status")
	m := noticeLine.FindStringSubmatch(stderr)
	if status != output.Unavailable || m == nil || !strings.Contains(stderr, "process "+strconv.Itoa(w.cmd.Process.Pid)) {
		t.Fatalf("dsh status after a kill exited %d:\n%s", status, stderr)
	}
	if _, err := os.Stat(m[1]); err != nil {
		t.Errorf("the named report: %v", err)
	}
	status, stdout, _ := w.run(t, ctx, "crash")
	if status != output.OK || strings.TrimSpace(stdout) != m[1] {
		t.Errorf("dsh crash exited %d with %q, want %s", status, stdout, m[1])
	}
}

// freePort is a TCP port free on loopback just now.
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	// Closed now so the port is free for the caller; the Cleanup is the
	// registered release (a second Close is a no-op).
	_ = ln.Close()
	t.Cleanup(func() { _ = ln.Close() })
	return port
}

// DH-ADR-CLI-4: --port and --bind choose the listener before reuse is decided.
// The running host's own port reuses it; another port, or port 0 (the system
// picks), starts a second host; the upstream --host is a usage error naming --bind.
//
//dsh:test DH-T-CLI-7
func TestWebAddressFlagsChooseTheHost(t *testing.T) {
	buildTestDsh(t) // before the deadline, which bounds the host and not the build shared by the test binary
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	w := startWeb(t, ctx)
	if status, _, stderr := w.run(t, ctx, "web", "--port", strconv.Itoa(w.port)); status != output.OK || !strings.Contains(stderr, "opened in the browser of the host") {
		t.Fatalf("dsh web --port %d exited %d:\n%s", w.port, status, stderr)
	}
	if status, _, stderr := w.run(t, ctx, "web", "--host", "0.0.0.0"); status != output.Usage || !strings.Contains(stderr, "--bind") {
		t.Errorf("dsh web --host exited %d:\n%s", status, stderr)
	}
	for i, args := range [][]string{{"--port", "0"}, {"--port=" + strconv.Itoa(freePort(t))}} {
		second := w.start(t, ctx, args...)
		if strings.Contains(second.stderr.String(), "opened in the browser of the host") {
			t.Errorf("dsh web %q reused the host:\n%s", args, second.stderr)
		}
		if recs := records(t, w.root); len(recs) != 2+i {
			t.Errorf("dsh web %q: runtime records %v, want %d hosts", args, recs, 2+i)
		}
	}
	if n := strings.Count(w.stderr.String(), testOpened); n != 2 {
		t.Errorf("the first host opened its browser %d times, want 2:\n%s", n, w.stderr)
	}
}

// A host whose lock is held but which does not answer is reported in both
// output modes: `dsh status` lists it beside the live host, names it on stderr
// and exits 4, and --json writes one document holding both.
//
//dsh:test DH-T-CLI-7
func TestStatusReportsAnUnreachableHost(t *testing.T) {
	buildTestDsh(t) // before the deadline, which bounds the host and not the build shared by the test binary
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	w := startWeb(t, ctx)
	run := home.New(w.root).Run()
	p := launch.PathsFor(run, "http://127.0.0.1:1")
	b, _ := json.Marshal(launch.Record{Origin: "http://127.0.0.1:1", PID: 4343, Profile: profile.Web, Socket: p.Socket})
	if err := os.WriteFile(p.Record, b, 0o600); err != nil {
		t.Fatal(err)
	}
	lock, err := fsx.TryLock(p.Lock)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Unlock() }()
	live := "process " + strconv.Itoa(w.cmd.Process.Pid)

	status, stdout, stderr := w.run(t, ctx, "status")
	if status != output.Unavailable || !strings.Contains(stdout, live) || !strings.Contains(stdout, "process 4343") ||
		!strings.Contains(stdout, "unreachable") || !strings.Contains(stderr, "4343") || strings.Count(stdout, "zone data: ") != 1 {
		t.Errorf("dsh status exited %d (one zone data line, the live host's):\nstdout %s\nstderr %s", status, stdout, stderr)
	}
	status, stdout, stderr = w.run(t, ctx, "status", "--json")
	var doc struct {
		Hosts []struct {
			PID      int    `json:"pid"`
			State    string `json:"state"`
			ZoneData string `json:"zoneData"`
		} `json:"hosts"`
	}
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatalf("dsh status --json wrote %q: %v", stdout, err)
	}
	states := map[int]string{}
	for _, h := range doc.Hosts {
		states[h.PID] = h.State
	}
	if status != output.Unavailable || states[w.cmd.Process.Pid] != "live" || states[4343] != "unreachable" || !strings.Contains(stderr, "4343") {
		t.Errorf("dsh status --json exited %d with %v:\nstderr %s", status, states, stderr)
	}
	for _, h := range doc.Hosts {
		if (h.PID == 4343) != (h.ZoneData == "") {
			t.Errorf("host %d (%s) zoneData %q: only the live host names its zone data", h.PID, h.State, h.ZoneData)
		}
	}
}

// The process-level half of DH-T-TEMPORAL-5's diagnostic proof (DH-LIB-TEMPORAL-R9),
// as DH-D-JOBS-4 reports it: `dsh status` names each live host's zone data source,
// the one the host read at its start, on the line under the host's and as zoneData
// in --json. The second process runs with another ZONEINFO, so the report is the
// host's. caltime's TestZoneDataSourceAnswers is the unit half.
//
//dsh:test DH-T-TEMPORAL-5
func TestStatusNamesTheZoneDataSource(t *testing.T) {
	buildTestDsh(t) // before the deadline, which bounds the host and not the build shared by the test binary
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	//lint:ignore SA1019 the copy is of the zone file Go itself ships
	src := filepath.Join(runtime.GOROOT(), "lib", "time", "zoneinfo.zip")
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read Go's zone data: %v", err)
	}
	zip := filepath.Join(t.TempDir(), "zoneinfo.zip")
	if err := os.WriteFile(zip, data, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZONEINFO", zip)
	w := startWeb(t, ctx)
	t.Setenv("ZONEINFO", filepath.Join(t.TempDir(), "client.zip"))
	want := "ZONEINFO=" + zip

	status, stdout, stderr := w.run(t, ctx, "status")
	lines := strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")
	if status != output.OK || len(lines) < 2 || !strings.Contains(lines[0], "process "+strconv.Itoa(w.cmd.Process.Pid)) || lines[1] != "zone data: "+want {
		t.Fatalf("dsh status exited %d, want the line %q under the host's:\n%s\n%s", status, "zone data: "+want, stdout, stderr)
	}
	status, stdout, stderr = w.run(t, ctx, "status", "--json")
	var doc struct {
		Hosts []struct {
			PID      int    `json:"pid"`
			ZoneData string `json:"zoneData"`
		} `json:"hosts"`
	}
	if status != output.OK || json.Unmarshal([]byte(stdout), &doc) != nil || len(doc.Hosts) != 1 || doc.Hosts[0].ZoneData != want {
		t.Fatalf("dsh status --json exited %d, want zoneData %q:\n%s\n%s", status, want, stdout, stderr)
	}
}

// dsh status prints a host's office engine: its path, version and the
// enforcement with what it leaves ungoverned (DH-E-MEDIA-2).
func TestStatusOfficeLineNamesEngineAndEnforcement(t *testing.T) {
	got := officeLine(office.Status{State: office.StateAvailable, Engine: office.EngineInfo{Path: `C:\LO\soffice.exe`, Version: "26.8.3", Enforcement: "partial", Ungoverned: "network"}})
	if want := "office\tavailable\tLibreOffice 26.8.3\tC:\\LO\\soffice.exe\tenforcement partial (network ungoverned)"; got != want {
		t.Fatalf("office line = %q, want %q", got, want)
	}
	if got := officeLine(office.Status{State: office.StateMissing, Reason: "was not found"}); got != "office\tmissing: LibreOffice was not found" {
		t.Fatalf("missing office line = %q", got)
	}
}
