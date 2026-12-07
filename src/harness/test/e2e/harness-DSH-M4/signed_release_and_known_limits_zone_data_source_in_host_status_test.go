//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/cucumber/godog"

	hostlaunch "github.com/smartpcr/agent-plugin/src/harness/internal/host/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/caltime"
)

// Stage 9.6 (implementation-plan; steps 23.17 and 30.1, DH-LIB-TEMPORAL-R9,
// DH-D-JOBS-4): the host names its zone data source in `dsh status`. Proofs, per
// the plan's [proof: ...] tags:
//   - each answer: in-process, ZoneDataSource's own search driven through its
//     seams (caltime.E2EZoneDataSource, the e2e build's export);
//   - dsh status: service:dsh-process, a real `dsh web` and a second `dsh` on one
//     temp home, the host's ZONEINFO a copy of Go's zoneinfo.zip;
//   - surface: golden, `dsh help --all --json` against the committed
//     internal/cli/testdata/cli/surface.golden;
//   - clean VM: service:clean-vm, the candidate rc-preflight installed as
//     dsh-rc-<version>\dsh.exe in the home of the VM named by DSH_CLEAN_VM_WIN.
//
// The dsh under test is built as the release builds it (.goreleaser.dsh.yaml:
// -trimpath, CGO_ENABLED=0, GOWORK=off), so it carries no Go root, as the
// candidate does. A gate scenario runs that build with ZONEINFO and GOROOT unset
// on this lane's own file system; it stands in for, and does not replace, the
// clean-VM row.
//
// Venues: every row but the clean VM's is @venue:gate. The @venue:clean-vm row
// runs when DSH_CLEAN_VM_WIN is set (the Windows host of the acceptance lane);
// once selected it is required, and a VM without the candidate fails it. The
// candidate's version is DSH_RC_VERSION, else the Tag of the "Stage 9.6
// candidate" table in evidence/DH-S-48.md.

const (
	zdsCleanVMEnv     = "DSH_CLEAN_VM_WIN"
	zdsRCVersionEnv   = "DSH_RC_VERSION"
	zdsEvidenceRel    = "docs/stories/harness-DSH-M4/evidence/DH-S-48.md"
	zdsCandidateTitle = "### Stage 9.6 candidate (zone data source)"
	zdsZoneLine       = "zone data: "
	zdsWithin         = 2 * time.Minute
)

// zdsModuleRel is the harness module's directory relative to this package.
var zdsModuleRel = filepath.Join("..", "..", "..")

// zdsSystemDirs are the system zone databases time.LoadLocation searches outside
// Windows, in its order.
var zdsSystemDirs = []string{"/usr/share/zoneinfo/", "/usr/share/lib/zoneinfo/", "/usr/lib/locale/TZ/", "/etc/zoneinfo/"}

var (
	zdsOuterT *testing.T
	zdsDsh    string // the release-shaped dsh, built once per suite
)

// zdsBuild builds ./cmd/dsh with the release flags into a directory removed when
// the suite ends.
func zdsBuild(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "dsh")
	if runtime.GOOS == "windows" {
		out += ".exe"
	}
	cmd := exec.Command("go", "build", "-trimpath", "-ldflags", "-s -w", "-o", out, "./cmd/dsh")
	cmd.Dir = zdsModuleRel
	cmd.Env = append(zdsWithout(os.Environ(), "GOWORK", "GOFLAGS", "CGO_ENABLED"), "GOWORK=off", "GOFLAGS=", "CGO_ENABLED=0")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build -trimpath ./cmd/dsh: %v\n%s", err, b)
	}
	return out
}

// zdsWithout is env without the variables named by keys (case-insensitively).
func zdsWithout(env []string, keys ...string) []string {
	var kept []string
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		if !slices.ContainsFunc(keys, func(x string) bool { return strings.EqualFold(k, x) }) {
			kept = append(kept, kv)
		}
	}
	return kept
}

// zdsEnv is a dsh process's environment: no SSH session, display, home, zone
// database or Go root of the test's own, then add.
func zdsEnv(add ...string) []string {
	var env []string
	for _, kv := range zdsWithout(os.Environ(), "DISPLAY", "DSH_HOME", "ZONEINFO", "GOROOT") {
		if !strings.HasPrefix(strings.ToUpper(kv), "SSH_") {
			env = append(env, kv)
		}
	}
	return append(env, add...)
}

type zdsResult struct {
	stdout, stderr string
	code           int
}

// zdsRun runs the built dsh with args, on root when it is set.
func zdsRun(root string, env []string, args ...string) (zdsResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), zdsWithin)
	defer cancel()
	if root != "" {
		args = append([]string{"--home", root}, args...)
	}
	cmd := exec.CommandContext(ctx, zdsDsh, args...)
	cmd.Env = env
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	r := zdsResult{stdout: out.String(), stderr: errb.String()}
	if cmd.ProcessState != nil {
		r.code = cmd.ProcessState.ExitCode()
	}
	if exit := (*exec.ExitError)(nil); err != nil && !errors.As(err, &exit) {
		return r, fmt.Errorf("dsh %v: %w", args, err)
	}
	return r, nil
}

// zdsBuf is a buffer a host's output is copied into while steps read it.
type zdsBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *zdsBuf) Write(p []byte) (int, error) { b.mu.Lock(); defer b.mu.Unlock(); return b.b.Write(p) }
func (b *zdsBuf) String() string              { b.mu.Lock(); defer b.mu.Unlock(); return b.b.String() }

// zdsHost is a `dsh web` running on a home of its own.
type zdsHost struct {
	dir, root string
	cmd       *exec.Cmd
	out       zdsBuf
	done      chan struct{}
}

// zdsStartHost starts `dsh web` with env on a new, empty home and waits for the
// runtime record naming its pid: the host is serving.
func zdsStartHost(s *zdsState, env []string) (*zdsHost, error) {
	// A short home: the control socket's path is bounded.
	dir, err := os.MkdirTemp("", "dshz-")
	if err != nil {
		return nil, err
	}
	h := &zdsHost{dir: dir, root: filepath.Join(dir, "home"), done: make(chan struct{})}
	h.cmd = exec.Command(zdsDsh, "--home", h.root, "web", "--port", "0", "--no-open")
	h.cmd.Env, h.cmd.Dir, h.cmd.Stdout, h.cmd.Stderr = env, dir, &h.out, &h.out
	if err := h.cmd.Start(); err != nil {
		_ = os.RemoveAll(dir)
		return nil, fmt.Errorf("dsh web: %w", err)
	}
	go func() { _ = h.cmd.Wait(); close(h.done) }()
	s.cleanup(h.stop)
	pid := h.cmd.Process.Pid
	deadline := time.NewTimer(zdsWithin)
	defer deadline.Stop()
	poll := time.NewTicker(50 * time.Millisecond)
	defer poll.Stop()
	for {
		recs, _ := filepath.Glob(filepath.Join(home.New(h.root).Run(), "web-*.json"))
		for _, p := range recs {
			var rec hostlaunch.Record
			if b, err := os.ReadFile(p); err == nil && json.Unmarshal(b, &rec) == nil && rec.PID == pid {
				return h, nil
			}
		}
		select {
		case <-h.done:
			return nil, fmt.Errorf("dsh web exited %d before it wrote its runtime record:\n%s", h.cmd.ProcessState.ExitCode(), h.out.String())
		case <-deadline.C:
			return nil, fmt.Errorf("dsh web (process %d) never wrote its runtime record:\n%s", pid, h.out.String())
		case <-poll.C:
		}
	}
}

// stop kills the host (the release dsh has no stop command) and removes its home.
func (h *zdsHost) stop() {
	_ = h.cmd.Process.Kill()
	<-h.done
	// Windows may hold the dead process's files briefly; retry the removal.
	for i := 0; i < 20 && os.RemoveAll(h.dir) != nil; i++ {
		<-time.After(100 * time.Millisecond)
	}
}

// zdsLineUnderHost is the line under the live host's line naming pid, and the
// number of zone data lines in out.
func zdsLineUnderHost(out string, pid int) (string, int, error) {
	lines := strings.Split(strings.TrimRight(strings.ReplaceAll(out, "\r\n", "\n"), "\n"), "\n")
	n := 0
	for _, l := range lines {
		if strings.HasPrefix(l, zdsZoneLine) {
			n++
		}
	}
	tag := "\tprocess " + strconv.Itoa(pid) + "\t"
	for i, l := range lines {
		if strings.Contains(l, tag) && strings.Contains(l, "\tlive\t") {
			if i+1 == len(lines) {
				return "", n, fmt.Errorf("the host's line is the last one:\n%s", out)
			}
			return lines[i+1], n, nil
		}
	}
	return "", n, fmt.Errorf("no live host line names process %d:\n%s", pid, out)
}

// ---------------------------------------------------------------------------
// Scenario state
// ---------------------------------------------------------------------------

type zdsState struct {
	cleanups []func()

	// seams
	goos, zoneinfo, goroot string
	present, probed, read  []string
	answer                 string

	// processes
	zip, other string
	host       *zdsHost
	text, js   zdsResult

	// surface
	golden []byte
	help   zdsResult

	// clean VM
	alias, version string
	vmOut          string
}

func (s *zdsState) cleanup(f func()) { s.cleanups = append(s.cleanups, f) }

func (s *zdsState) close() {
	for i := len(s.cleanups) - 1; i >= 0; i-- {
		s.cleanups[i]()
	}
	s.cleanups = nil
}

// ---------------------------------------------------------------------------
// Scenario: Each zone-data answer is reachable
// ---------------------------------------------------------------------------

// zdsPath is p of a Gherkin row as the search names it on this OS.
func (s *zdsState) zdsPath(p string) string {
	return filepath.Clean(filepath.FromSlash(strings.ReplaceAll(p, "{goroot}", filepath.ToSlash(s.goroot))))
}

func (s *zdsState) injectedSeams(goos, zoneinfo, present string) error {
	// A Go root that does not exist: only the injected probe answers for it.
	s.goos, s.zoneinfo, s.goroot = goos, zoneinfo, filepath.Join(os.TempDir(), "zds-no-such-goroot")
	for _, p := range strings.Split(present, ",") {
		if p = strings.TrimSpace(p); p != "" {
			s.present = append(s.present, s.zdsPath(p))
		}
	}
	return nil
}

func (s *zdsState) zoneDataSourceRuns() error {
	s.answer = caltime.E2EZoneDataSource(
		func(k string) string {
			s.read = append(s.read, k)
			if k == "ZONEINFO" {
				return s.zoneinfo
			}
			return ""
		},
		func(p string) bool {
			s.probed = append(s.probed, p)
			return slices.Contains(s.present, filepath.Clean(p))
		},
		s.goroot, s.goos)
	return nil
}

func (s *zdsState) returns(want string) error {
	if rest, ok := strings.CutPrefix(want, "goroot:"); ok {
		want = "goroot:" + s.zdsPath(rest)
	}
	if s.answer != want {
		return fmt.Errorf("ZoneDataSource = %q, want %q (goos %s, ZONEINFO %q, present %q, probed %q)", s.answer, want, s.goos, s.zoneinfo, s.present, s.probed)
	}
	if !slices.Contains(s.read, "ZONEINFO") {
		return fmt.Errorf("the search never read ZONEINFO (read %q)", s.read)
	}
	if s.zoneinfo != "" && len(s.probed) != 0 {
		return fmt.Errorf("ZONEINFO answers first, yet the search probed %q", s.probed)
	}
	for _, p := range s.probed {
		if s.goos == "windows" && !strings.HasPrefix(p, s.goroot) {
			return fmt.Errorf("on windows the search probed %s, outside the Go root", p)
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Scenario: dsh status names the zone data source
// ---------------------------------------------------------------------------

func (s *zdsState) goZoneinfoCopy() error {
	out, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		return fmt.Errorf("go env GOROOT: %w", err)
	}
	src := filepath.Join(strings.TrimSpace(string(out)), "lib", "time", "zoneinfo.zip")
	b, err := os.ReadFile(src)
	if err != nil {
		return fmt.Errorf("read Go's zone data: %w", err)
	}
	dir, err := os.MkdirTemp("", "dshz-zip-")
	if err != nil {
		return err
	}
	s.cleanup(func() { _ = os.RemoveAll(dir) })
	s.zip, s.other = filepath.Join(dir, "zoneinfo.zip"), filepath.Join(dir, "client-only.zip")
	return os.WriteFile(s.zip, b, 0o600)
}

func (s *zdsState) webWithZoneinfo(_ string) error {
	h, err := zdsStartHost(s, zdsEnv("ZONEINFO="+s.zip))
	s.host = h
	return err
}

func (s *zdsState) statusFromSecond(_, _ string) error {
	env := zdsEnv("ZONEINFO=" + s.other)
	var err error
	if s.text, err = zdsRun(s.host.root, env, "status"); err != nil {
		return err
	}
	s.js, err = zdsRun(s.host.root, env, "status", "--json")
	fmt.Printf("    evidence: host process %d, dsh status:\n%s", s.host.cmd.Process.Pid, s.text.stdout)
	return err
}

func (s *zdsState) textHasZoneLine(_ string) error {
	if s.text.code != 0 {
		return fmt.Errorf("dsh status exited %d:\n%s%s", s.text.code, s.text.stdout, s.text.stderr)
	}
	line, n, err := zdsLineUnderHost(s.text.stdout, s.host.cmd.Process.Pid)
	if err != nil {
		return err
	}
	if want := zdsZoneLine + "ZONEINFO=" + s.zip; line != want || n != 1 {
		return fmt.Errorf("the line under the host's is %q (%d zone data lines), want the one line %q:\n%s", line, n, want, s.text.stdout)
	}
	return nil
}

func (s *zdsState) jsonHasZoneData(_ string) error {
	var doc struct {
		Hosts []struct {
			PID      int    `json:"pid"`
			State    string `json:"state"`
			ZoneData string `json:"zoneData"`
		} `json:"hosts"`
	}
	if s.js.code != 0 {
		return fmt.Errorf("dsh status --json exited %d:\n%s%s", s.js.code, s.js.stdout, s.js.stderr)
	}
	if err := json.Unmarshal([]byte(s.js.stdout), &doc); err != nil {
		return fmt.Errorf("dsh status --json printed no JSON value: %v\n%s", err, s.js.stdout)
	}
	want := "ZONEINFO=" + s.zip
	if len(doc.Hosts) != 1 || doc.Hosts[0].PID != s.host.cmd.Process.Pid || doc.Hosts[0].State != "live" || doc.Hosts[0].ZoneData != want {
		return fmt.Errorf("dsh status --json hosts %+v, want the one live host %d with zoneData %q", doc.Hosts, s.host.cmd.Process.Pid, want)
	}
	return nil
}

func (s *zdsState) neitherNamesOther() error {
	if strings.Contains(s.text.stdout, s.other) || strings.Contains(s.js.stdout, s.other) {
		return fmt.Errorf("dsh status reported the second process's ZONEINFO %s, not the host's:\n%s\n%s", s.other, s.text.stdout, s.js.stdout)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Scenario: Status surface golden
// ---------------------------------------------------------------------------

func (s *zdsState) builtDshAndGolden(rel string) error {
	b, err := os.ReadFile(filepath.Join(zdsModuleRel, filepath.FromSlash(rel)))
	if err != nil {
		return fmt.Errorf("the committed surface golden: %w", err)
	}
	if len(b) == 0 {
		return errors.New("the committed surface golden is empty")
	}
	s.golden = b
	return nil
}

func (s *zdsState) helpRuns(line string) error {
	f := strings.Fields(line)
	if len(f) < 2 || f[0] != "dsh" {
		return fmt.Errorf("%q is not a dsh command line", line)
	}
	var err error
	s.help, err = zdsRun("", zdsEnv(), f[1:]...)
	return err
}

func (s *zdsState) helpEqualsGolden(code int) error {
	if s.help.code != code {
		return fmt.Errorf("exited %d, want %d:\n%s", s.help.code, code, s.help.stderr)
	}
	got := []byte(s.help.stdout)
	if bytes.Equal(got, s.golden) {
		return nil
	}
	gl, wl := bytes.Split(got, []byte("\n")), bytes.Split(s.golden, []byte("\n"))
	for i := range max(len(gl), len(wl)) {
		var g, w []byte
		if i < len(gl) {
			g = gl[i]
		}
		if i < len(wl) {
			w = wl[i]
		}
		if !bytes.Equal(g, w) {
			return fmt.Errorf("the binary's surface differs from the golden at line %d:\n got: %q\nwant: %q", i+1, g, w)
		}
	}
	return fmt.Errorf("the binary's surface differs from the golden (%d bytes vs %d)", len(got), len(s.golden))
}

func (s *zdsState) statusEntryDocuments(name string) error {
	var doc struct {
		Commands []struct {
			Name    string `json:"name"`
			Options []struct {
				Name string `json:"name"`
				Help string `json:"help"`
			} `json:"options"`
		} `json:"commands"`
	}
	if err := json.Unmarshal(s.golden, &doc); err != nil {
		return fmt.Errorf("the surface golden is not JSON: %w", err)
	}
	for _, c := range doc.Commands {
		if c.Name != name {
			continue
		}
		for _, o := range c.Options {
			if o.Name == "json" && strings.Contains(o.Help, "zone data line") && strings.Contains(o.Help, "zoneData") {
				return nil
			}
		}
		return fmt.Errorf("%s options %+v: no --json help documents the zone data line and zoneData", name, c.Options)
	}
	return fmt.Errorf("the surface has no %q entry", name)
}

func (s *zdsState) statusHelpNamesSources() error {
	r, err := zdsRun("", zdsEnv(), "status", "--help")
	if err != nil {
		return err
	}
	text := strings.Join(strings.Fields(r.stdout+r.stderr), " ")
	for _, want := range []string{`"zone data: <source>"`, "ZONEINFO=<value>", "system:<dir>", "goroot:<zip>", "embedded", "zoneData", "no zone data line"} {
		if !strings.Contains(text, want) {
			return fmt.Errorf("dsh status --help (exit %d) does not say %q:\n%s%s", r.code, want, r.stdout, r.stderr)
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Scenario: A release-shaped build reports the lane's zone data
// ---------------------------------------------------------------------------

func (s *zdsState) releaseShapedHost() error {
	h, err := zdsStartHost(s, zdsEnv())
	s.host = h
	return err
}

func (s *zdsState) statusRunsFromSecond(_ string) error {
	var err error
	s.text, err = zdsRun(s.host.root, zdsEnv(), "status")
	fmt.Printf("    evidence: release-shaped host process %d on %s, dsh status:\n%s", s.host.cmd.Process.Pid, runtime.GOOS, s.text.stdout)
	return err
}

// laneZoneData is what this lane's file system gives a build with no Go root and
// no ZONEINFO: the first system database outside Windows, else the embedded copy.
func laneZoneData(onWindows string) string {
	if runtime.GOOS == "windows" {
		return onWindows
	}
	for _, d := range zdsSystemDirs {
		if _, err := os.Stat(filepath.Join(d, "UTC")); err == nil {
			return "system:" + d
		}
	}
	return "embedded"
}

func (s *zdsState) laneLineUnderHost(onWindows string) error {
	if s.text.code != 0 {
		return fmt.Errorf("dsh status exited %d:\n%s%s", s.text.code, s.text.stdout, s.text.stderr)
	}
	line, n, err := zdsLineUnderHost(s.text.stdout, s.host.cmd.Process.Pid)
	if err != nil {
		return err
	}
	if want := zdsZoneLine + laneZoneData(onWindows); line != want || n != 1 {
		return fmt.Errorf("the line under the host's is %q (%d zone data lines), want the one line %q:\n%s", line, n, want, s.text.stdout)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Scenario: The new candidate reports embedded zone data (clean VM)
// ---------------------------------------------------------------------------

// zdsSSH runs args on the VM within timeout; exit 255 is ssh's own failure.
func (s *zdsState) zdsSSH(timeout time.Duration, args ...string) (string, int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ssh", append([]string{"-o", "BatchMode=yes", "-o", "ConnectTimeout=10", s.alias}, args...)...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	code := 0
	if exit := (*exec.ExitError)(nil); errors.As(err, &exit) {
		code, err = exit.ExitCode(), nil
	}
	if err == nil && code == 255 {
		err = fmt.Errorf("ssh to %s failed: %s", s.alias, strings.TrimSpace(errb.String()))
	}
	return strings.ReplaceAll(out.String(), "\r\n", "\n"), code, err
}

func (s *zdsState) cleanVM() error {
	if s.alias = strings.TrimSpace(os.Getenv(zdsCleanVMEnv)); s.alias == "" {
		return fmt.Errorf("%s is not set: it names the clean Windows VM's OpenSSH alias (E7)", zdsCleanVMEnv)
	}
	if _, err := exec.LookPath("ssh"); err != nil {
		return errors.New("ssh is not on PATH")
	}
	out, code, err := s.zdsSSH(zdsWithin, "where.exe", "go")
	if err == nil && code != 1 {
		err = fmt.Errorf("clean VM %s: `where.exe go` exited %d (%s): go is reachable or the search failed", s.alias, code, strings.TrimSpace(out))
	}
	if err != nil {
		return err
	}
	if _, code, err = s.zdsSSH(zdsWithin, "cmd", "/c", "if defined ZONEINFO (exit 3) else (exit 0)"); err == nil && code != 0 {
		err = fmt.Errorf("clean VM %s has ZONEINFO set (exit %d)", s.alias, code)
	}
	return err
}

// zdsCandidateVersion is DSH_RC_VERSION, else the Tag the Stage 9.6 candidate
// table of evidence/DH-S-48.md records, without its v.
func zdsCandidateVersion() (string, error) {
	if v := strings.TrimSpace(os.Getenv(zdsRCVersionEnv)); v != "" {
		return strings.TrimPrefix(v, "v"), nil
	}
	b, err := os.ReadFile(filepath.Join(zdsModuleRel, "..", "..", filepath.FromSlash(zdsEvidenceRel)))
	if err != nil {
		return "", fmt.Errorf("the committed %s: %w", zdsEvidenceRel, err)
	}
	_, section, ok := strings.Cut(strings.ReplaceAll(string(b), "\r\n", "\n"), zdsCandidateTitle+"\n")
	if !ok {
		return "", fmt.Errorf("%s has no %q section", zdsEvidenceRel, zdsCandidateTitle)
	}
	rows := 0
	for _, l := range strings.Split(section, "\n") {
		if strings.HasPrefix(l, "#") {
			break
		}
		if !strings.HasPrefix(l, "|") {
			if rows > 0 {
				break
			}
			continue
		}
		if rows++; rows <= 2 { // the header and its rule
			continue
		}
		if tag := strings.TrimSpace(strings.Split(l, "|")[1]); tag != "" {
			return strings.TrimPrefix(strings.Trim(tag, "`"), "v"), nil
		}
	}
	return "", fmt.Errorf("no Stage 9.6 candidate: %s unset and %s records no tag", zdsRCVersionEnv, zdsEvidenceRel)
}

func (s *zdsState) candidateInstalled() error {
	var err error
	if s.version, err = zdsCandidateVersion(); err != nil {
		return err
	}
	out, code, err := s.zdsSSH(zdsWithin, "cmd", "/c", `dsh-rc-`+s.version+`\dsh.exe`, "--version")
	if err == nil && (code != 0 || !strings.HasPrefix(out, "dsh "+s.version+" (")) {
		err = fmt.Errorf(`clean VM %s: dsh-rc-%s\dsh.exe --version exited %d printing %q, want "dsh %s ("`, s.alias, s.version, code, strings.TrimSpace(out), s.version)
	}
	return err
}

// zdsVMScript starts the candidate's `dsh web` on a new, empty home, waits for
// its runtime record, runs `dsh status` between markers, then kills the host
// and removes the home. No SSH, ZONEINFO or GOROOT variable reaches dsh.
const zdsVMScript = `$ErrorActionPreference = 'Continue'
$ProgressPreference = 'SilentlyContinue'
Get-ChildItem Env:SSH_* -ErrorAction SilentlyContinue | Remove-Item -ErrorAction SilentlyContinue
Remove-Item Env:ZONEINFO, Env:GOROOT, Env:DSH_HOME -ErrorAction SilentlyContinue
$dsh = Join-Path $HOME 'dsh-rc-%s\dsh.exe'
$dir = Join-Path ([IO.Path]::GetTempPath()) ('dshz-' + [guid]::NewGuid().ToString('N').Substring(0, 8))
$root = Join-Path $dir 'home'
New-Item -ItemType Directory -Path $dir | Out-Null
$p = $null
try {
  $p = Start-Process -FilePath $dsh -ArgumentList @('--home', ('"' + $root + '"'), 'web', '--port', '0', '--no-open') -PassThru -NoNewWindow -RedirectStandardOutput (Join-Path $dir 'web.out') -RedirectStandardError (Join-Path $dir 'web.err')
  $deadline = (Get-Date).AddMinutes(2)
  while (-not (Test-Path (Join-Path $root 'run\web-*.json'))) {
    if ($p.HasExited) { Write-Output ('ZDS-WEB-EXITED ' + $p.ExitCode); Get-Content (Join-Path $dir 'web.err'); exit 2 }
    if ((Get-Date) -gt $deadline) { Write-Output 'ZDS-WEB-NOT-READY'; exit 2 }
    Start-Sleep -Milliseconds 250
  }
  Write-Output ('ZDS-HOST ' + $p.Id)
  Write-Output 'ZDS-STATUS-BEGIN'
  & $dsh --home $root status
  Write-Output ('ZDS-STATUS-END ' + $LASTEXITCODE)
} finally {
  if ($p -and -not $p.HasExited) { Stop-Process -Id $p.Id -Force -ErrorAction SilentlyContinue; $p.WaitForExit(10000) | Out-Null }
  Remove-Item -Recurse -Force $dir -ErrorAction SilentlyContinue
}
`

// zdsEncoded is script as powershell -EncodedCommand takes it: base64 UTF-16LE.
func zdsEncoded(script string) string {
	u := utf16.Encode([]rune(script))
	b := make([]byte, 2*len(u))
	for i, c := range u {
		binary.LittleEndian.PutUint16(b[2*i:], c)
	}
	return base64.StdEncoding.EncodeToString(b)
}

var zdsStatusBlock = regexp.MustCompile(`(?s)ZDS-HOST (\d+)\nZDS-STATUS-BEGIN\n(.*)ZDS-STATUS-END (-?\d+)`)

func (s *zdsState) vmHostStatus(_ string) error {
	script := fmt.Sprintf(zdsVMScript, s.version)
	// The script waits up to zdsWithin for the host, then runs dsh status and
	// its finally cleanup; the extra minute lets that cleanup and its
	// diagnostic markers finish before ssh is killed.
	out, code, err := s.zdsSSH(zdsWithin+time.Minute, "powershell", "-NoProfile", "-NonInteractive", "-EncodedCommand", zdsEncoded(script))
	s.vmOut = out
	if err != nil {
		return err
	}
	m := zdsStatusBlock.FindStringSubmatch(out)
	if code != 0 || m == nil || m[3] != "0" {
		return fmt.Errorf("clean VM %s: the candidate's host and dsh status (exit %d) did not both run:\n%s", s.alias, code, out)
	}
	fmt.Printf("    evidence: clean VM %s, dsh %s host process %s, dsh status:\n%s", s.alias, s.version, m[1], m[2])
	return nil
}

func (s *zdsState) vmHasLine(want string) error {
	m := zdsStatusBlock.FindStringSubmatch(s.vmOut)
	if m == nil {
		return fmt.Errorf("no dsh status output from the VM:\n%s", s.vmOut)
	}
	pid, _ := strconv.Atoi(m[1])
	line, n, err := zdsLineUnderHost(m[2], pid)
	if err != nil {
		return err
	}
	if line != want || n != 1 {
		return fmt.Errorf("clean VM %s: the line under the host's is %q (%d zone data lines), want %q:\n%s", s.alias, line, n, want, m[2])
	}
	fmt.Printf("    evidence: %s passed on the clean VM %s (dsh %s): %s\n", zdsCleanVMScenario, s.alias, s.version, line)
	return nil
}

// ---------------------------------------------------------------------------
// Wiring
// ---------------------------------------------------------------------------

func InitializeScenario_signed_release_and_known_limits_zone_data_source_in_host_status(ctx *godog.ScenarioContext) {
	s := &zdsState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		if zdsOuterT == nil || zdsDsh == "" {
			return c, errors.New("the suite must run from TestE2E_signed_release_and_known_limits_zone_data_source_in_host_status")
		}
		*s = zdsState{}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, _ error) (context.Context, error) {
		s.close()
		return c, nil
	})

	ctx.Step(`^injected zone seams on a "([^"]*)" lane with ZONEINFO "([^"]*)" and only the files "([^"]*)" present$`, s.injectedSeams)
	ctx.Step(`^ZoneDataSource runs with those seams$`, s.zoneDataSourceRuns)
	ctx.Step(`^it returns "([^"]+)"$`, s.returns)

	ctx.Step(`^a copy of Go's zoneinfo\.zip in a temp directory$`, s.goZoneinfoCopy)
	ctx.Step(`^a real "(dsh web)" started on a temp home with ZONEINFO set to that copy$`, s.webWithZoneinfo)
	ctx.Step(`^"(dsh status)" and "(dsh status --json)" run from a second dsh process whose ZONEINFO names another file$`, s.statusFromSecond)
	ctx.Step(`^the text output has the line "(zone data: ZONEINFO=<that path>)" right under the host's line$`, s.textHasZoneLine)
	ctx.Step(`^the JSON host entry has zoneData equal to "(ZONEINFO=<that path>)"$`, s.jsonHasZoneData)
	ctx.Step(`^neither output names the second process's ZONEINFO$`, s.neitherNamesOther)

	ctx.Step(`^the built dsh and the committed surface golden "([^"]+)"$`, s.builtDshAndGolden)
	ctx.Step(`^"(dsh help --all --json)" runs$`, s.helpRuns)
	ctx.Step(`^it exits (\d+) and its output equals the surface golden byte for byte$`, s.helpEqualsGolden)
	ctx.Step(`^the "([^"]+)" entry documents the zone data line and the zoneData field$`, s.statusEntryDocuments)
	ctx.Step(`^"dsh status --help" names the four zone data sources$`, s.statusHelpNamesSources)

	ctx.Step(`^a dsh built with the release flags and started on an empty home with ZONEINFO and GOROOT unset$`, s.releaseShapedHost)
	ctx.Step(`^"(dsh status)" runs from a second dsh process$`, s.statusRunsFromSecond)
	ctx.Step(`^the line under the host's is the zone data this lane gives a release build, "([^"]+)" on Windows$`, s.laneLineUnderHost)

	ctx.Step(`^the clean Windows VM named by DSH_CLEAN_VM_WIN, with no go on its PATH and ZONEINFO unset$`, s.cleanVM)
	ctx.Step(`^the Stage 9\.6 candidate installed on it by rc-preflight$`, s.candidateInstalled)
	ctx.Step(`^its host starts on an empty home and "(dsh status)" runs$`, s.vmHostStatus)
	ctx.Step(`^the output has the line "([^"]+)"$`, s.vmHasLine)
}

// zdsCleanVMScenario names the @venue:clean-vm scenario in the skip and evidence
// lines the lab pipelines grep for.
const zdsCleanVMScenario = "The new candidate reports embedded zone data"

// zdsSelection selects the venues: the gate rows always, the clean-VM row when
// DSH_CLEAN_VM_WIN names the VM. Off that lane it returns the deselecting tag
// and the skip line the suite reports, which names the missing input; with the
// alias set the row runs and a missing candidate fails it rather than skipping.
func zdsSelection(getenv func(string) string) (tags, skipped string) {
	if strings.TrimSpace(getenv(zdsCleanVMEnv)) != "" {
		return "", ""
	}
	return "~@venue:clean-vm", fmt.Sprintf("%s skipped: @venue:clean-vm (service:clean-vm) runs only on the acceptance lane "+
		"(e2e-signed-release-and-known-limits-zone-data.yml, src/harness/test/e2e/signed-release-and-known-limits/azure-pipeline.yml); missing %s",
		zdsCleanVMScenario, zdsCleanVMEnv)
}

func TestZdsSelectionReportsTheCleanVMSkip(t *testing.T) {
	env := map[string]string{}
	tags, skipped := zdsSelection(func(k string) string { return env[k] })
	if tags != "~@venue:clean-vm" || !strings.HasPrefix(skipped, zdsCleanVMScenario+" skipped:") || !strings.HasSuffix(skipped, "missing "+zdsCleanVMEnv) {
		t.Fatalf("without %s: tags %q, skip line %q", zdsCleanVMEnv, tags, skipped)
	}
	env[zdsCleanVMEnv] = "clean-vm-win"
	if tags, skipped = zdsSelection(func(k string) string { return env[k] }); tags != "" || skipped != "" {
		t.Fatalf("with %s: tags %q, skip line %q, want every row selected and no skip", zdsCleanVMEnv, tags, skipped)
	}
}

// TestE2E_signed_release_and_known_limits_zone_data_source_in_host_status runs
// the Stage 9.6 scenarios: the zone data source's four answers, `dsh status`
// naming it from a real host, the status surface golden and, on the acceptance
// lane, the candidate on the clean Windows VM.
func TestE2E_signed_release_and_known_limits_zone_data_source_in_host_status(t *testing.T) {
	zdsOuterT = t
	zdsDsh = zdsBuild(t)
	tags, skipped := zdsSelection(os.Getenv)
	if skipped != "" {
		t.Log(skipped)
		fmt.Println(skipped)
	}
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_signed_release_and_known_limits_zone_data_source_in_host_status,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"signed_release_and_known_limits_zone_data_source_in_host_status.feature"},
			Tags:     tags,
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("zone data source in host status scenarios failed")
	}
}
