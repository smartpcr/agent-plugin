//go:build scenario

package scenarios

import (
	"archive/zip"
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// The Python SDK scenarios of Stage 7.4 step 39.20 (python-sdk.md §9):
// DH-E-PYSDK-1, -2 and -3 install the acceptance wheels of the draft release
// that .github/workflows/dsh-acceptance-wheel.yml builds (M4-C-12) into a new
// environment outside the checkout and drive them from the Python program
// below. Every run downloads the wheels, checks them against the release's
// SHA256SUMS and records each wheel's file name and SHA-256.

// pysdkTargets is the wheel table of src/harness/internal/release/pywheel
// (which a scenario may not import): GOOS/GOARCH to the platform tags of the
// wheel an installer must choose. Any other platform gets the pure wheel.
var pysdkTargets = map[string]string{
	"linux/amd64":   "manylinux_2_17_x86_64.manylinux2014_x86_64.musllinux_1_1_x86_64",
	"linux/arm64":   "manylinux_2_17_aarch64.manylinux2014_aarch64.musllinux_1_1_aarch64",
	"darwin/amd64":  "macosx_13_0_x86_64",
	"darwin/arm64":  "macosx_13_0_arm64",
	"windows/amd64": "win_amd64",
	"windows/arm64": "win_arm64",
}

// pysdkTarget is the platform tag of the wheel this machine must install.
func pysdkTarget() string {
	if tag, ok := pysdkTargets[runtime.GOOS+"/"+runtime.GOARCH]; ok {
		return tag
	}
	return "any"
}

// pysdkDriver is the Python side. Its one argument is a JSON file holding the
// mode and its inputs; it prints one JSON object per line.
const pysdkDriver = `import json, os, sys, threading, time, zipfile
cfg = json.load(open(sys.argv[1], encoding="utf-8"))
def out(**kw):
    print(json.dumps(kw), flush=True)
import dsh_sdk
from dsh_sdk import Harness, RuntimeNotFoundError, TransportClosedError, runtime_path, verify_runtime, wire
mode = cfg["mode"]
pending, asked = [], []
def allow(req, cancelled):
    asked.append(req.tool_name)
    pending.append(cancelled)
    try:
        return wire.ApprovalResult(outcome="allowed-once")
    finally:
        pending.remove(cancelled)
def harness():
    return Harness(cfg["home"], cwd=cfg["workspace"], on_approval=allow)
def evs(events):
    return [{"seq": e.seq, "type": e.type, "data": e.data} for e in events]
def history(s):
    got, after = [], None
    while True:
        h = s.history(after_seq=after)
        got += h.events
        after = h.last_seq
        if not h.more:
            return got
def identity():
    dist = [d for d in os.listdir(os.path.dirname(os.path.dirname(dsh_sdk.__file__))) if d.startswith("dsh_sdk-") and d.endswith(".dist-info")]
    tags = []
    for d in dist:
        for line in open(os.path.join(os.path.dirname(os.path.dirname(dsh_sdk.__file__)), d, "WHEEL"), encoding="utf-8"):
            if line.startswith("Tag:"):
                tags.append(line.split(":", 1)[1].strip())
    r = {"file": dsh_sdk.__file__, "prefix": sys.prefix, "python": sys.version, "dist": dist, "tags": tags}
    try:
        r["runtime"] = runtime_path()
        rt = verify_runtime()
        r["verified"], r["version"] = True, rt.version
    except RuntimeNotFoundError as e:
        r["verified"], r["error"] = False, str(e)
    return r
def built(res):
    # A handshake naming no build is resolved by the SDK with "<bin> --version"
    # (client.probe_build) before check_build; report the build it checked.
    if res.server_info.version:
        return res.server_info.version
    from dsh_sdk.client import probe_build
    return probe_build([runtime_path()], os.environ)
def started(s, after, marker):
    while True:
        for e in history(s):
            if e.seq > after and e.type == "tool/call" and marker in json.dumps(e.data):
                return
        time.sleep(0.5)
if mode == "identity":
    r = identity()
    if r["verified"]:
        h = harness()
        r["handshake"] = built(h.start())
        h.close()
    else:
        try:
            harness().start()
            r["start"] = "started"
        except RuntimeNotFoundError as e:
            r["start"] = "RuntimeNotFoundError: " + str(e)
    out(step="identity", **r)
elif mode == "flip":
    p = runtime_path()
    with open(p, "r+b") as f:
        f.seek(os.path.getsize(p) // 2)
        b = f.read(1)
        f.seek(-1, 1)
        f.write(bytes([b[0] ^ 0xFF]))
    try:
        verify_runtime()
        out(step="flip", path=p, error="")
    except RuntimeNotFoundError as e:
        out(step="flip", path=p, error=str(e))
elif mode == "pysdk1":
    r = identity()
    h = harness()
    r["handshake"] = built(h.start())
    out(step="identity", **r)
    if not r["verified"] or (r["handshake"] or "").lstrip("v") != (r.get("version") or "").lstrip("v"):
        h.close()
        sys.exit(0)
    s = h.session(cwd=cfg["workspace"])
    w = s.run(cfg["write"], timeout=cfg["within"])
    out(step="write", session=s.id, asked=len(asked), finish=w.finish_reason, events=evs(w.events))
    box = {}
    t = threading.Thread(target=lambda: box.update(r=s.run(cfg["sleep"], timeout=cfg["within"])), daemon=True)
    t.start()
    started(s, w.last_seq, cfg["marker"])
    at = time.monotonic()
    s.cancel()
    t.join(cfg["cancel_within"])
    c = box.get("r")
    out(step="cancel", finish=c.finish_reason if c else "", seconds=time.monotonic() - at, events=evs(c.events) if c else [])
    out(step="closed", exit=h.close())
    h2 = harness()
    s2 = h2.resume(s.id)
    hist = evs(history(s2))
    a = s2.run(cfg["read"], timeout=cfg["within"])
    out(step="resumed", history=hist, answer=a.final_response, finish=a.finish_reason)
    h2.close()
elif mode == "pysdk3a" or mode == "pysdk3b":
    h = harness()
    h.start()
    s = h.session(cwd=cfg["workspace"])
    box = {}
    def run():
        try:
            box["r"] = s.run(cfg["sleep"], timeout=cfg["within"])
        except BaseException as e:
            box["e"] = e
    t = threading.Thread(target=run, daemon=True)
    t.start()
    started(s, 0, cfg["marker"])
    out(step="ready", session=s.id, pid=h._transport.proc.pid)
    t.join(cfg["within"])
    e = box.get("e")
    seen = [c.is_set() for c in pending]
    again = ""
    try:
        s.history()
    except BaseException as x:
        again = type(x).__name__
    out(step="raised", type=type(e).__name__ if e else "", exit_code=getattr(e, "exit_code", None),
        tail=getattr(e, "stderr_tail", ""), again=again, handlers=seen)
    h.close()
elif mode == "resume":
    h = harness()
    s = h.resume(cfg["session"])
    out(step="resumed", history=evs(history(s)))
    h.close()
`

// pysdkLine is one line the driver printed.
type pysdkLine struct {
	Step      string
	File      string
	Prefix    string
	Python    string
	Dist      []string
	Tags      []string
	Runtime   string
	Verified  bool
	Version   string
	Error     string
	Handshake string
	Start     string
	Path      string
	Session   string
	Pid       int
	Asked     int
	Finish    string
	Seconds   float64
	Exit      *int
	Events    []pysdkEvent
	History   []pysdkEvent
	Answer    string
	Type      string
	ExitCode  *int `json:"exit_code"`
	Tail      any
	Again     string
	Handlers  []bool
}

// pysdkEvent is one session event as the driver saw it.
type pysdkEvent struct {
	Seq  int64
	Type string
	Data json.RawMessage
}

// pysdkRelease downloads every wheel and SHA256SUMS of the draft release
// DSH_SCENARIO_PYSDK_RELEASE names into a new folder, checks each wheel's
// SHA-256 against the file and records each wheel's name and SHA-256 in the
// log and in the file DSH_SCENARIO_PYSDK_RECORD names (M4-C-12). It returns the
// folder and the wheels by name.
func pysdkRelease(t *testing.T, s *scenario.S) (string, map[string]string) {
	t.Helper()
	var rel struct{ Repo, Tag string }
	connectInput(t, "DSH_SCENARIO_PYSDK_RELEASE", &rel, func() bool {
		return strings.Count(rel.Repo, "/") == 1 && strings.HasPrefix(rel.Tag, "dsh-acceptance-v")
	})
	dir := acpDir(t, s, "wheels")
	cmd := exec.Command("gh", "release", "download", rel.Tag, "--repo", rel.Repo, "--pattern", "*.whl", "--pattern", "SHA256SUMS", "--dir", dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("gh release download %s: %v\n%s", rel.Tag, err, out)
	}
	sums, err := os.ReadFile(filepath.Join(dir, "SHA256SUMS"))
	if err != nil {
		t.Fatal(err)
	}
	listed, err := pysdkSums(string(sums))
	if err != nil {
		t.Fatal(err)
	}
	wheels := map[string]string{}
	files, _ := filepath.Glob(filepath.Join(dir, "*.whl"))
	for _, f := range files {
		wheels[filepath.Base(f)] = pysdkHash(t, f)
	}
	if len(wheels) != len(pysdkTargets)+1 {
		t.Errorf("the release %s holds %d wheels, want %d (six targets and the pure wheel)", rel.Tag, len(wheels), len(pysdkTargets)+1)
	}
	if !maps.Equal(wheels, listed) {
		t.Fatalf("the wheels of %s do not match its SHA256SUMS:\nfiles %v\nlisted %v", rel.Tag, wheels, listed)
	}
	var record strings.Builder
	for _, name := range slices.Sorted(maps.Keys(wheels)) {
		t.Logf("wheel %s sha256 %s", name, wheels[name])
		record.WriteString(rel.Tag + " " + name + " " + wheels[name] + "\n")
	}
	f, err := os.OpenFile(need(t, "DSH_SCENARIO_PYSDK_RECORD", "the file the run's wheel names and SHA-256 are appended to"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(record.String()); err != nil {
		t.Fatal(err)
	}
	return dir, wheels
}

// pysdkSums parses sha256sum output ("<hex>  ./<name>" or "<hex> *<name>").
func pysdkSums(text string) (map[string]string, error) {
	out := map[string]string{}
	for _, l := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if strings.TrimSpace(l) == "" {
			continue
		}
		hash, name, ok := strings.Cut(l, " ")
		name = strings.TrimPrefix(strings.TrimPrefix(strings.TrimLeft(name, " "), "*"), "./")
		if !ok || len(hash) != 64 || name == "" {
			return nil, fmt.Errorf("SHA256SUMS line %q is not \"<sha256>  <file>\"", l)
		}
		out[name] = strings.ToLower(hash)
	}
	return out, nil
}

// pysdkHash is the hex SHA-256 of the file at path.
func pysdkHash(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// pysdkEnviron is the environment of the installers and the driver: the
// inherited one without PYTHONPATH, DSH_BIN and DSH_HOME (the wheel's own
// binary and the scenario's home must be the ones used), plus extra.
func pysdkEnviron(extra ...string) []string {
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if !slices.ContainsFunc([]string{"PYTHONPATH", "DSH_BIN", "DSH_HOME", "VIRTUAL_ENV"}, func(n string) bool { return strings.EqualFold(n, name) }) {
			env = append(env, kv)
		}
	}
	return append(env, extra...)
}

// pysdkInstall creates a new environment for python with installer ("pip" or
// "uv") outside the checkout and installs dsh_sdk by name from the wheel
// folder with no index. It returns the environment's interpreter and its
// script folder; a failing install fails the scenario with the installer log.
func pysdkInstall(t *testing.T, s *scenario.S, installer, python, wheels string) (string, string) {
	t.Helper()
	venv := filepath.Join(s.TempDir(), "venv-"+installer)
	scripts, exe := "bin", "python"
	if runtime.GOOS == "windows" {
		scripts, exe = "Scripts", "python.exe"
	}
	py := filepath.Join(venv, scripts, exe)
	steps := [][]string{{python, "-m", "venv", venv}, {py, "-m", "pip", "install", "--no-index", "--find-links", wheels, "dsh_sdk"}}
	if installer == "uv" {
		steps = [][]string{{"uv", "venv", "--python", python, venv}, {"uv", "pip", "install", "--python", py, "--no-index", "--find-links", wheels, "dsh_sdk"}}
	}
	for _, argv := range steps {
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Dir, cmd.Env = s.TempDir(), pysdkEnviron()
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s with %s: %v\ninstaller log:\n%s", strings.Join(argv, " "), python, err, out)
		}
	}
	return py, filepath.Join(venv, scripts)
}

// pysdkConfig writes the driver and its JSON input for mode beside each other
// in a new folder outside the checkout and returns the two paths.
func pysdkConfig(t *testing.T, s *scenario.S, mode string, cfg map[string]any) (string, string) {
	t.Helper()
	dir := acpDir(t, s, "driver-"+mode+"-"+acpMarker("d"))
	cfg["mode"] = mode
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	prog, in := filepath.Join(dir, "driver.py"), filepath.Join(dir, "input.json")
	if os.WriteFile(prog, []byte(pysdkDriver), 0o644) != nil || os.WriteFile(in, data, 0o644) != nil {
		t.Fatalf("cannot write the driver into %s", dir)
	}
	return prog, in
}

// pysdkDrive runs the driver in mode to its end and returns its lines; a
// failed run fails the scenario with its standard error.
func pysdkDrive(t *testing.T, s *scenario.S, py, mode string, cfg map[string]any, env ...string) []pysdkLine {
	t.Helper()
	prog, in := pysdkConfig(t, s, mode, cfg)
	cmd := exec.Command(py, prog, in)
	cmd.Dir, cmd.Env = s.TempDir(), pysdkEnviron(env...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("driver %s: %v\nstandard error:\n%s", mode, err, stderr.String())
	}
	lines, err := pysdkParse(string(out))
	if err != nil {
		t.Fatalf("driver %s printed %q: %v", mode, out, err)
	}
	return lines
}

// pysdkParse decodes the driver's lines.
func pysdkParse(out string) ([]pysdkLine, error) {
	var lines []pysdkLine
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if l = strings.TrimSpace(l); l == "" {
			continue
		}
		var line pysdkLine
		if err := json.Unmarshal([]byte(l), &line); err != nil {
			return nil, err
		}
		lines = append(lines, line)
	}
	return lines, nil
}

// pysdkStep is the line of step; a missing step fails the scenario.
func pysdkStep(t *testing.T, lines []pysdkLine, step string) pysdkLine {
	t.Helper()
	for _, l := range lines {
		if l.Step == step {
			return l
		}
	}
	t.Fatalf("the driver printed no %q line: %+v", step, lines)
	return pysdkLine{}
}

// pysdkHome writes the operator's layer as the home's user layer: the SDK
// starts `dsh --home H --profile sdk` with no --layer.
func pysdkHome(t *testing.T, s *scenario.S) {
	t.Helper()
	layer, err := os.ReadFile(acpLayer(t, s, "DSH_SCENARIO_PYSDK_LAYER"))
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(s.Home, "config")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "layer.yml"), layer, 0o600); err != nil {
		t.Fatal(err)
	}
}

// pysdkIdentity checks step 2 of DH-E-PYSDK-1: dsh_sdk came from the new
// environment and not a checkout, runtime_path() is inside it, verify_runtime()
// passed and the handshake's build equals the wheel's version (the build the
// SDK resolved with --version when the wire serverInfo names none).
func pysdkIdentity(t *testing.T, id pysdkLine, venv string) {
	t.Helper()
	inside := func(p, dir string) bool {
		rel, err := filepath.Rel(dir, p)
		return err == nil && !strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel)
	}
	if !inside(id.File, venv) || strings.Contains(filepath.ToSlash(id.File), "src/sdk/python") {
		t.Errorf("dsh_sdk was imported from %s, not from the environment %s", id.File, venv)
	}
	if !inside(id.Runtime, filepath.Dir(id.File)) {
		t.Errorf("runtime_path() is %s, outside the installed package %s", id.Runtime, filepath.Dir(id.File))
	}
	if !id.Verified || id.Version == "" {
		t.Errorf("verify_runtime() failed: %s", id.Error)
	}
	if strings.TrimPrefix(id.Handshake, "v") != strings.TrimPrefix(id.Version, "v") {
		t.Errorf("the handshake reports build %q, the wheel is %q", id.Handshake, id.Version)
	}
}

// pysdkLeft is every process whose command line holds one of needles.
func pysdkLeft(t *testing.T, needles ...string) map[int]string {
	t.Helper()
	left, err := extProcs(needles...)
	if err != nil {
		t.Fatal(err)
	}
	return left
}

// pysdkCancel bounds a cancelled run's end after cancel().
const pysdkCancel = 60 * time.Second

// pysdkWheelBinary is the hex SHA-256 of the entry dsh_sdk/_bin/<name> inside
// the wheel at path: the release carries no checksum file of the bare
// binaries, so the wheel the release's SHA256SUMS verified stands for it.
func pysdkWheelBinary(t *testing.T, path, name string) string {
	t.Helper()
	zr, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name != "dsh_sdk/_bin/"+name {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		defer rc.Close()
		h := sha256.New()
		if _, err := io.Copy(h, rc); err != nil {
			t.Fatal(err)
		}
		return hex.EncodeToString(h.Sum(nil))
	}
	t.Fatalf("%s holds no dsh_sdk/_bin/%s", path, name)
	return ""
}

// pysdkChosen is the wheel file name an installer chose, rebuilt from the
// installed dist-info folder and its WHEEL tags ("py3-none-<platform>").
func pysdkChosen(id pysdkLine) (string, error) {
	if len(id.Dist) != 1 || len(id.Tags) == 0 {
		return "", fmt.Errorf("installed dist-info %v with tags %v", id.Dist, id.Tags)
	}
	version := strings.TrimSuffix(strings.TrimPrefix(id.Dist[0], "dsh_sdk-"), ".dist-info")
	var platforms []string
	for _, tag := range id.Tags {
		p, ok := strings.CutPrefix(tag, "py3-none-")
		if !ok {
			return "", fmt.Errorf("WHEEL tag %q is not py3-none-<platform>", tag)
		}
		platforms = append(platforms, p)
	}
	return "dsh_sdk-" + version + "-py3-none-" + strings.Join(platforms, ".") + ".whl", nil
}

// pysdkStream starts the driver in mode and returns its lines as they come;
// the driver is killed at cleanup if it still runs.
func pysdkStream(t *testing.T, s *scenario.S, py, mode string, cfg map[string]any, env ...string) (*exec.Cmd, <-chan pysdkLine) {
	t.Helper()
	prog, in := pysdkConfig(t, s, mode, cfg)
	cmd := exec.Command(py, prog, in)
	cmd.Dir, cmd.Env, cmd.Stderr = s.TempDir(), pysdkEnviron(env...), os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		t.Fatalf("driver %s did not start: %v", mode, err)
	}
	lines := make(chan pysdkLine, 16)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer close(lines)
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			var l pysdkLine
			if json.Unmarshal(sc.Bytes(), &l) == nil {
				lines <- l
			}
		}
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-done
		_ = cmd.Wait()
	})
	return cmd, lines
}

// pysdkNext is the next line of step from lines within d.
func pysdkNext(t *testing.T, lines <-chan pysdkLine, step string, d time.Duration) pysdkLine {
	t.Helper()
	deadline := time.After(d)
	for {
		select {
		case l, ok := <-lines:
			if !ok {
				t.Fatalf("the driver ended without a %q line", step)
			}
			if l.Step == step {
				return l
			}
		case <-deadline:
			t.Fatalf("no %q line from the driver within %s", step, d)
		}
	}
}

// pysdkHonest checks a resumed session after a kill: its last turn closed as
// interrupted, the call marked with marker is answered tools/not-started or
// tools/outcome-unknown, and it was called once (nothing replayed).
func pysdkHonest(t *testing.T, hist []pysdkEvent, marker string) {
	t.Helper()
	calls, closed, kind := 0, false, ""
	for _, e := range hist {
		switch {
		case e.Type == "tool/call" && strings.Contains(string(e.Data), marker):
			calls++
		case e.Type == "tool/result" && calls > 0:
			closed = closed || strings.Contains(string(e.Data), "tools/not-started") || strings.Contains(string(e.Data), "tools/outcome-unknown")
		case e.Type == "turn/end":
			var end struct{ Reason struct{ Kind string } }
			_ = json.Unmarshal(e.Data, &end)
			kind = end.Reason.Kind
		}
	}
	if calls != 1 || !closed || kind != "interrupted" {
		t.Errorf("after resume: %d calls of %s (want 1), closed not-started/outcome-unknown %v, last turn %q (want interrupted)", calls, marker, closed, kind)
	}
}

// TestInstalledWheelDrivesApprovalCancelResume is the DH-E-PYSDK-1 scenario.
//
// Given the acceptance wheels of the draft release (downloaded, checked against
// its SHA256SUMS and recorded), a new environment on the oldest supported
// Python outside the checkout with PYTHONPATH unset, the owner's key, a new
// home holding the operator's layer and a new workspace,
// When pip installs dsh_sdk from the wheel folder with no index, the driver
// checks the identity, asks for a file through the shell with an allow-once
// handler, starts a long command and cancels it, closes, starts a new Harness
// on the home, resumes, reads the history and asks for the file back,
// Then the identity holds before any prompt; the handler was called, the file
// holds the content and the run completed; the cancelled run ended aborted
// within pysdkCancel; no dsh process or child remains after close; the
// history holds every event of both runs once and in order; the answer holds
// the content.
// Cleanup: the environment, the home and the workspace go with the test.
//
// Inputs: DSH_OWNER_RUNTIME_KEY; DSH_SCENARIO_PYSDK_LAYER (over {workspace});
// DSH_SCENARIO_PYSDK_RELEASE, JSON {repo, tag}; DSH_SCENARIO_PYSDK_PYTHON,
// interpreters oldest first, ";"-separated; DSH_SCENARIO_PYSDK_RECORD.
//
//dsh:scenario DH-E-PYSDK-1
func TestInstalledWheelDrivesApprovalCancelResume(t *testing.T) {
	scenario.Run(t, "DH-E-PYSDK-1", scenario.Needs{
		OS: []string{"linux", "darwin", "windows"}, Programs: []string{"gh"}, Deadline: 45 * time.Minute,
		Env: []string{"DSH_OWNER_RUNTIME_KEY", "DSH_SCENARIO_PYSDK_LAYER", "DSH_SCENARIO_PYSDK_RELEASE", "DSH_SCENARIO_PYSDK_PYTHON", "DSH_SCENARIO_PYSDK_RECORD"},
	}, func(s *scenario.S) {
		wheels, _ := pysdkRelease(t, s)
		py, _ := pysdkInstall(t, s, "pip", needList(t, "DSH_SCENARIO_PYSDK_PYTHON", "the supported interpreters, oldest first")[0], wheels)
		pysdkHome(t, s)
		file, content, marker := filepath.Join(s.Workspace, "pysdk1.txt"), acpMarker("pysdk1"), acpMarker("pysdk1-sleep")
		lines := pysdkDrive(t, s, py, "pysdk1", map[string]any{
			"home": s.Home, "workspace": s.Workspace, "within": acpWithin.Seconds(), "cancel_within": pysdkCancel.Seconds(), "marker": marker,
			"write": "Use your shell tool to write exactly this text, and nothing else, to the file " + file + ": " + content,
			"sleep": acpSleep(marker),
			"read":  "Read the file " + file + " and reply with its content exactly.",
		}, acpOwnerKey(t)...)
		pysdkIdentity(t, pysdkStep(t, lines, "identity"), filepath.Dir(filepath.Dir(py)))
		w := pysdkStep(t, lines, "write")
		if w.Asked < 1 || w.Finish != "completed" || !acpHolds(file, content) {
			t.Errorf("write: handler called %d times, finish %q, file holds the content %v", w.Asked, w.Finish, acpHolds(file, content))
		}
		c := pysdkStep(t, lines, "cancel")
		if c.Finish != "aborted" || c.Seconds > pysdkCancel.Seconds() {
			t.Errorf("cancel: finish %q after %.1fs, want aborted within %s", c.Finish, c.Seconds, pysdkCancel)
		}
		pysdkStep(t, lines, "closed")
		for _, needle := range []string{s.Home, marker} {
			if left := pysdkLeft(t, needle); len(left) > 0 {
				t.Errorf("after close() these processes remain: %v", left)
			}
		}
		r := pysdkStep(t, lines, "resumed")
		at := map[int64]int{}
		for i, e := range r.History {
			if _, dup := at[e.Seq]; dup {
				t.Errorf("history holds seq %d twice", e.Seq)
			}
			at[e.Seq] = i
		}
		prev := -1
		for _, e := range append(w.Events, c.Events...) {
			i, ok := at[e.Seq]
			if !ok || i <= prev {
				t.Errorf("history lacks seq %d (%s) or holds it out of order", e.Seq, e.Type)
			}
			prev = i
		}
		if len(w.Events) == 0 || len(c.Events) == 0 {
			t.Errorf("the runs reported %d and %d events", len(w.Events), len(c.Events))
		}
		if !strings.Contains(r.Answer, content) {
			t.Errorf("the resumed answer %q lacks the file's content %q", r.Answer, content)
		}
	})
}

// TestInstallersChooseAndVerifyWheel is the DH-E-PYSDK-2 scenario on this
// machine (one row of the target table, or the platform with no wheel).
//
// Given every wheel of the draft release in a local folder (checked and
// recorded), the oldest and newest supported Python and the pip and uv
// installers,
// When each installer installs dsh_sdk by name from the folder into a new
// environment for each interpreter, and the driver reports the chosen wheel,
// `dsh --version` runs through the console command, verify_runtime() and a
// handshake run, and one byte of the binary is flipped before verify_runtime()
// runs again,
// Then the chosen wheel is the table's; the console prints the bundled
// version; verify passes and the handshake reports it; the binary's SHA-256
// equals the binary in the verified wheel; after the flip verify fails naming
// the file. On a platform with no wheel the pure wheel is chosen and start()
// raises RuntimeNotFoundError naming dsh_bin.
// Cleanup: the environments and homes go with the test.
//
// Inputs: DSH_SCENARIO_PYSDK_RELEASE; DSH_SCENARIO_PYSDK_PYTHON (oldest first,
// newest last); DSH_SCENARIO_PYSDK_RECORD.
//
//dsh:scenario DH-E-PYSDK-2
func TestInstallersChooseAndVerifyWheel(t *testing.T) {
	scenario.Run(t, "DH-E-PYSDK-2", scenario.Needs{
		Programs: []string{"gh", "uv"}, Deadline: 30 * time.Minute,
		Env: []string{"DSH_SCENARIO_PYSDK_RELEASE", "DSH_SCENARIO_PYSDK_PYTHON", "DSH_SCENARIO_PYSDK_RECORD"},
	}, func(s *scenario.S) {
		wheels, sums := pysdkRelease(t, s)
		pythons := needList(t, "DSH_SCENARIO_PYSDK_PYTHON", "the supported interpreters, oldest first")
		if len(pythons) < 2 {
			t.Fatalf("DSH_SCENARIO_PYSDK_PYTHON names %d interpreters, want the oldest and the newest", len(pythons))
		}
		target, want := pysdkTarget(), ""
		for name := range sums {
			if strings.HasSuffix(name, "-py3-none-"+target+".whl") {
				want = name
			}
		}
		if want == "" {
			t.Fatalf("the release has no wheel for %s", target)
		}
		dsh := "dsh"
		if runtime.GOOS == "windows" {
			dsh = "dsh.exe"
		}
		for _, installer := range []string{"pip", "uv"} {
			for _, python := range []string{pythons[0], pythons[len(pythons)-1]} {
				what := installer + " with " + python
				py, scripts := pysdkInstall(t, s, installer, python, wheels)
				cfg := map[string]any{"home": acpDir(t, s, "home"), "workspace": s.Workspace}
				id := pysdkStep(t, pysdkDrive(t, s, py, "identity", cfg), "identity")
				if chosen, err := pysdkChosen(id); err != nil || chosen != want {
					t.Errorf("%s chose %q (%v), the table names %s", what, chosen, err, want)
				}
				if target == "any" {
					if !strings.HasPrefix(id.Start, "RuntimeNotFoundError") || !strings.Contains(id.Start, "dsh_bin") {
						t.Errorf("%s: start() on the pure wheel gave %q, want RuntimeNotFoundError naming dsh_bin", what, id.Start)
					}
					continue
				}
				cmd := exec.Command(filepath.Join(scripts, dsh), "--version")
				cmd.Dir, cmd.Env = s.TempDir(), pysdkEnviron()
				out, err := cmd.Output()
				if f := strings.Fields(string(out)); err != nil || len(f) < 2 || strings.TrimPrefix(f[1], "v") != strings.TrimPrefix(id.Version, "v") {
					t.Errorf("%s: dsh --version printed %q (%v), the wheel carries %q", what, out, err, id.Version)
				}
				if !id.Verified || strings.TrimPrefix(id.Handshake, "v") != strings.TrimPrefix(id.Version, "v") {
					t.Errorf("%s: verify_runtime() %v (%s), handshake %q", what, id.Verified, id.Error, id.Handshake)
				}
				if got, inWheel := pysdkHash(t, id.Runtime), pysdkWheelBinary(t, filepath.Join(wheels, want), dsh); got != inWheel {
					t.Errorf("%s: the installed binary has sha256 %s, the verified wheel's %s", what, got, inWheel)
				}
				if f := pysdkStep(t, pysdkDrive(t, s, py, "flip", cfg), "flip"); f.Error == "" || !strings.Contains(f.Error, f.Path) {
					t.Errorf("%s: verify_runtime() after the flip gave %q, want a failure naming %s", what, f.Error, f.Path)
				}
			}
		}
	})
}

// TestKilledHostAndClientLeaveHonestSession is the DH-E-PYSDK-3 scenario.
//
// Given the environment of DH-E-PYSDK-1 and a session running a sleeping
// shell command,
// When (A) the dsh process is killed from outside while run() waits, and (B)
// in a fresh session the Python process is killed while the host runs the
// command; after each a new client resumes the session,
// Then (A) run() raised TransportClosedError with the exit status and the
// standard-error tail, every handler pending then saw its cancellation and a
// further call failed the same way; (B) the host and every process it started
// end within acpGone; in both the resumed session closed the turn interrupted
// and answered the call not-started or outcome-unknown, called once.
// Cleanup: processes left of either case are killed; the directories go with
// the test.
//
// Inputs: as DH-E-PYSDK-1.
//
//dsh:scenario DH-E-PYSDK-3
func TestKilledHostAndClientLeaveHonestSession(t *testing.T) {
	scenario.Run(t, "DH-E-PYSDK-3", scenario.Needs{
		OS: []string{"linux", "darwin", "windows"}, Programs: []string{"gh"}, Deadline: 45 * time.Minute,
		Env: []string{"DSH_OWNER_RUNTIME_KEY", "DSH_SCENARIO_PYSDK_LAYER", "DSH_SCENARIO_PYSDK_RELEASE", "DSH_SCENARIO_PYSDK_PYTHON", "DSH_SCENARIO_PYSDK_RECORD"},
	}, func(s *scenario.S) {
		wheels, _ := pysdkRelease(t, s)
		py, _ := pysdkInstall(t, s, "pip", needList(t, "DSH_SCENARIO_PYSDK_PYTHON", "the supported interpreters, oldest first")[0], wheels)
		pysdkHome(t, s)
		key := acpOwnerKey(t)
		cfg := func(marker string) map[string]any {
			return map[string]any{"home": s.Home, "workspace": s.Workspace, "within": acpWithin.Seconds(), "marker": marker, "sleep": acpSleep(marker)}
		}
		markA, markB := acpMarker("pysdk3-a"), acpMarker("pysdk3-b")
		t.Cleanup(func() {
			for _, m := range []string{markA, markB} {
				left, _ := extProcs(m)
				for pid := range left {
					if p, err := os.FindProcess(pid); err == nil {
						_ = p.Kill()
					}
				}
			}
		})

		_, lines := pysdkStream(t, s, py, "pysdk3a", cfg(markA), key...)
		ready := pysdkNext(t, lines, "ready", acpWithin)
		host, err := os.FindProcess(ready.Pid)
		if err != nil || host.Kill() != nil {
			t.Fatalf("cannot kill dsh pid %d: %v", ready.Pid, err)
		}
		raised := pysdkNext(t, lines, "raised", acpGone)
		if raised.Type != "TransportClosedError" || raised.ExitCode == nil || raised.Tail == nil || raised.Again != "TransportClosedError" {
			t.Errorf("case A: run() raised %q (exit %v, tail %v), a further call %q; want TransportClosedError with both",
				raised.Type, raised.ExitCode, raised.Tail, raised.Again)
		}
		if slices.Contains(raised.Handlers, false) {
			t.Errorf("case A: a handler pending at the kill did not see its cancellation: %v", raised.Handlers)
		}
		cfgA := cfg(markA)
		cfgA["session"] = ready.Session
		pysdkHonest(t, pysdkStep(t, pysdkDrive(t, s, py, "resume", cfgA, key...), "resumed").History, markA)

		client, lines := pysdkStream(t, s, py, "pysdk3b", cfg(markB), key...)
		ready = pysdkNext(t, lines, "ready", acpWithin)
		tree, err := acpTree(ready.Pid)
		if err != nil {
			t.Fatal(err)
		}
		if err := client.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		for _, pid := range append(tree, ready.Pid) {
			goneWithin(t, pid, "case B: a process of the host's tree", acpGone)
		}
		if left := pysdkLeft(t, markB); len(left) > 0 {
			t.Errorf("case B: processes of the command remain: %v", left)
		}
		cfgB := cfg(markB)
		cfgB["session"] = ready.Session
		pysdkHonest(t, pysdkStep(t, pysdkDrive(t, s, py, "resume", cfgB, key...), "resumed").History, markB)
	})
}
