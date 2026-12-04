//go:build scenario

package scenarios

import (
	"archive/zip"
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// The Python SDK scenarios of Stage 7.4 step 39.20 (python-sdk.md §9):
// DH-E-PYSDK-1, -2 and -3 install the acceptance wheels of the draft release
// that .github/workflows/dsh-acceptance-wheel.yml builds (M4-C-12) into a new
// environment outside the checkout and drive them from the Python program
// below on this lane's E7 clean machine (no Go, reached over OpenSSH). Every
// run downloads the wheels on the controller, checks them against the
// release's SHA256SUMS, copies them to the machine, checks them there again
// and records each wheel's file name and SHA-256.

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

// pysdkDriver is the Python side, run on the clean machine. A first argument
// starting with "--" is a tool mode (process listing, kill, reap, hashes, the
// marked sleeping command) that needs no dsh_sdk. Otherwise its one argument
// is a JSON file holding the mode and its inputs, its first input line the
// variables to set (the key, never on disk or a command line); it prints one
// JSON object per line.
const pysdkDriver = `import json, os, signal, subprocess, sys, threading, time
def out(**kw):
    print(json.dumps(kw), flush=True)
def ps():
    if sys.platform == "win32":
        text = subprocess.run(["powershell", "-NoProfile", "-NonInteractive", "-Command",
                               "Get-CimInstance Win32_Process | Select-Object ProcessId,ParentProcessId,CommandLine | ConvertTo-Json -Compress"],
                              capture_output=True, text=True, check=True).stdout
        rows = json.loads(text or "[]")
        rows = [rows] if isinstance(rows, dict) else rows
        return [(r["ProcessId"], r["ParentProcessId"], r.get("CommandLine") or "") for r in rows]
    if os.path.isdir("/proc/self"):
        got = []
        for d in os.listdir("/proc"):
            if not d.isdigit():
                continue
            try:
                with open("/proc/" + d + "/cmdline", "rb") as f:
                    cmd = f.read().replace(b"\0", b" ").decode("utf-8", "replace").strip()
                with open("/proc/" + d + "/stat") as f:
                    st = f.read()
                got.append((int(d), int(st[st.rindex(")") + 2:].split()[1]), cmd))
            except (OSError, ValueError, IndexError):
                pass
        return got
    text = subprocess.run(["ps", "-axo", "pid=,ppid=,command="], capture_output=True, text=True, check=True).stdout
    got = []
    for line in text.splitlines():
        f = line.split(None, 2)
        if len(f) >= 2:
            got.append((int(f[0]), int(f[1]), f[2] if len(f) > 2 else ""))
    return got
def tree(pid, procs):
    seen, order = {pid}, []
    while True:
        more = [p for p, pp, _ in procs if pp in seen and p not in seen]
        if not more:
            return order
        seen.update(more)
        order += more
def ancestors(procs):
    parent, up, at = {p: pp for p, pp, _ in procs}, set(), os.getpid()
    while at not in up:
        up.add(at)
        if at not in parent:
            break
        at = parent[at]
    return up
def kill(pid):
    try:
        os.kill(pid, getattr(signal, "SIGKILL", signal.SIGTERM))
        return True
    except OSError:
        return False
def sleeper(marker, procs):
    hits = {p: pp for p, pp, c in procs if marker in c and "--sleep" in c and p != os.getpid()}
    leaves = [p for p in hits if p not in hits.values()]
    return leaves[0] if leaves else 0
def history(s):
    got, after = [], None
    while True:
        h = s.history(after_seq=after)
        got += h.events
        after = h.last_seq
        if not h.more:
            return got
def started(s, after, marker, within):
    # Ready means the marked command runs as a process, not only that the
    # history holds its tool/call (appended before approval and launch).
    end, called = time.monotonic() + within, False
    while time.monotonic() < end:
        called = called or any(e.seq > after and e.type == "tool/call" and marker in json.dumps(e.data) for e in history(s))
        if called:
            child = sleeper(marker, ps())
            if child:
                return called, child
        time.sleep(0.5)
    return called, 0
def private(path):
    # dsh refuses a home others can read: on Windows every folder needs a
    # protected access list naming only the user, SYSTEM and Administrators.
    if sys.platform == "win32":
        sid = subprocess.run(["whoami", "/user", "/fo", "csv", "/nh"], capture_output=True, text=True, check=True).stdout.strip().split(",")[-1].strip('"')
        grants = []
        for who in (sid, "S-1-5-18", "S-1-5-32-544"):
            grants += ["/grant:r", "*" + who + ":(OI)(CI)F"]
        subprocess.run(["icacls", path, "/inheritance:r"] + grants + ["/T", "/C", "/Q"], capture_output=True, text=True, check=True)
        return
    for d, _, files in os.walk(path):
        os.chmod(d, 0o700)
        for f in files:
            os.chmod(os.path.join(d, f), 0o600)
if sys.argv[1].startswith("--"):
    tool, args = sys.argv[1], sys.argv[2:]
    if tool == "--info":
        import platform
        out(platform=sys.platform, machine=platform.machine(), root=os.path.realpath(args[0]), python=sys.executable)
    elif tool == "--ps":
        out(procs=[{"pid": p, "ppid": pp, "cmd": c} for p, pp, c in ps()])
    elif tool == "--kill":
        out(killed=[int(p) for p in args if kill(int(p))])
    elif tool == "--reap":
        procs = ps()
        mine = ancestors(procs)
        every = []
        for p, _, c in procs:
            if p not in mine and any(n in c for n in args):
                every += [q for q in [p] + tree(p, procs) if q not in mine and q not in every]
        out(killed=[p for p in every if kill(p)])
    elif tool == "--rmtree":
        import shutil
        for _ in range(10):
            shutil.rmtree(args[0], ignore_errors=True)
            if not os.path.exists(args[0]):
                break
            time.sleep(1)
        out(removed=not os.path.exists(args[0]))
    elif tool == "--sums" or tool == "--sha":
        import hashlib
        def sha(p):
            h = hashlib.sha256()
            with open(p, "rb") as f:
                for b in iter(lambda: f.read(1 << 20), b""):
                    h.update(b)
            return h.hexdigest()
        if tool == "--sha":
            out(sha=sha(args[0]))
        else:
            out(sums={n: sha(os.path.join(args[0], n)) for n in sorted(os.listdir(args[0])) if n.endswith(".whl")})
    elif tool == "--sleep":
        time.sleep(float(args[0]))
        print(args[1], flush=True)
    elif tool == "--readiness":
        # started() against a session whose history holds the marked call.
        class Page:
            def __init__(self, events):
                self.events, self.last_seq, self.more = events, len(events), False
        class Call:
            seq, type, data = 1, "tool/call", {"input": {"command": args[0]}}
        class Session:
            def history(self, after_seq=None):
                return Page([Call()])
        at = time.monotonic()
        called, child = started(Session(), 0, args[0], float(args[1]))
        out(step="readiness", called=called, child=child, seconds=time.monotonic() - at)
    sys.exit(0)
cfg = json.load(open(sys.argv[1], encoding="utf-8"))
os.environ.update(json.loads(sys.stdin.readline() or "{}"))
for name in ("PYTHONPATH", "DSH_BIN", "DSH_HOME", "VIRTUAL_ENV"):
    os.environ.pop(name, None)
os.makedirs(cfg["home"], exist_ok=True)
private(cfg["home"])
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
def identity():
    site = os.path.dirname(os.path.dirname(dsh_sdk.__file__))
    dist = [d for d in os.listdir(site) if d.startswith("dsh_sdk-") and d.endswith(".dist-info")]
    tags = []
    for d in dist:
        for line in open(os.path.join(site, d, "WHEEL"), encoding="utf-8"):
            if line.startswith("Tag:"):
                tags.append(line.split(":", 1)[1].strip())
    r = {"file": os.path.realpath(dsh_sdk.__file__), "prefix": os.path.realpath(sys.prefix), "python": sys.version, "dist": dist, "tags": tags}
    try:
        r["runtime"] = os.path.realpath(runtime_path())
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
def not_started(h, s, called):
    out(step="not-started", called=called, within=cfg["within"])
    s.cancel()
    h.close()
    sys.exit(3)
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
    holds = open(cfg["file"], encoding="utf-8-sig").read() if os.path.exists(cfg["file"]) else ""
    out(step="write", session=s.id, asked=len(asked), finish=w.finish_reason, holds=holds, events=evs(w.events))
    box = {}
    t = threading.Thread(target=lambda: box.update(r=s.run(cfg["sleep"], timeout=cfg["within"])), daemon=True)
    t.start()
    called, child = started(s, w.last_seq, cfg["marker"], cfg["within"])
    if not child:
        not_started(h, s, called)
    at = time.monotonic()
    s.cancel()
    t.join(cfg["cancel_within"])
    c = box.get("r")
    out(step="cancel", child=child, finish=c.finish_reason if c else "", seconds=time.monotonic() - at, events=evs(c.events) if c else [])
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
    called, child = started(s, 0, cfg["marker"], cfg["within"])
    if not child:
        not_started(h, s, called)
    out(step="ready", session=s.id, pid=h._transport.proc.pid, child=child, self=os.getpid())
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

// The bounds of the steps on the clean machine.
const (
	// pysdkToolWithin bounds one tool mode of the driver or a --version.
	pysdkToolWithin = 2 * time.Minute
	// pysdkCopyWithin bounds a download or a copy to the machine.
	pysdkCopyWithin = 15 * time.Minute
	// pysdkInstallWithin bounds one step of an installation.
	pysdkInstallWithin = 10 * time.Minute
	// pysdkShortWithin bounds a driver run without a model turn.
	pysdkShortWithin = 5 * time.Minute
	// pysdkCancel bounds a cancelled run's end after cancel().
	pysdkCancel = 60 * time.Second
)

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
	Child     int
	Self      int
	Called    bool
	Asked     int
	Finish    string
	Holds     string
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

// pysdkVMEnv names the OpenSSH alias of this lane's E7 clean machine, the one
// the clean-vm preflight checks (acceptance.CleanVMEnvFor): the Linux lane
// installs on the Linux clean VM, the Windows lane on the Windows one.
func pysdkVMEnv() string {
	if runtime.GOOS == "windows" {
		return "DSH_CLEAN_VM_WIN"
	}
	return "DSH_CLEAN_VM_WSL"
}

// pysdkVM is the E7 clean machine of a PYSDK scenario: a fresh machine without
// Go, reached over OpenSSH. The controller (this test) downloads and checks
// the release and copies the wheels, the driver and its inputs there with scp;
// every installation, driver run, process listing and kill happens there over
// ssh. With no alias (the unit tests) the same steps run on this machine.
type pysdkVM struct {
	alias   string // the OpenSSH alias; "" is this machine
	rel     string // the scenario's folder, relative to the login folder there
	stage   string // the local folder copied there
	python  string // the base interpreter there (the oldest supported)
	root    string // the scenario's folder there, absolute
	windows bool
	goos    string
	goarch  string
	runs    int
}

// pysdkSafe is what a word of a command on the machine may hold: the command
// goes through the login shell there (sh or cmd.exe) unquoted, so text with
// spaces travels in the driver's JSON input instead.
var pysdkSafe = regexp.MustCompile(`^[A-Za-z0-9_.:/\\=+,@~-]+$`)

func (vm *pysdkVM) sep() string {
	if vm.windows {
		return `\`
	}
	return "/"
}

// path is the path of parts under the scenario's folder on the machine.
func (vm *pysdkVM) path(parts ...string) string {
	return strings.Join(append([]string{vm.root}, parts...), vm.sep())
}

func (vm *pysdkVM) where() string {
	if vm.alias == "" {
		return "this machine"
	}
	return vm.alias
}

// pysdkExec runs argv on the controller from dir, feeding stdin, and returns
// its standard output and error. Past within it is killed and fails; a start
// still running when the test ends is killed by its cleanup.
func pysdkExec(t *testing.T, within time.Duration, dir, stdin string, argv ...string) (string, string, error) {
	t.Helper()
	cmd := exec.Command(argv[0], argv[1:]...)
	var stdout, stderr strings.Builder
	cmd.Dir, cmd.Stdout, cmd.Stderr, cmd.WaitDelay = dir, &stdout, &stderr, 5*time.Second
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	if err := cmd.Start(); err != nil {
		return "", "", err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	select {
	case err := <-done:
		return stdout.String(), stderr.String(), err
	case <-time.After(within):
		_ = cmd.Process.Kill()
		<-done
		return stdout.String(), stderr.String(), fmt.Errorf("%s did not end within %s", argv[0], within)
	}
}

// pysdkOver is argv run on the machine: through ssh, each word checked.
func pysdkOver(t *testing.T, vm *pysdkVM, argv ...string) []string {
	t.Helper()
	if vm.alias == "" {
		return argv
	}
	for _, a := range argv {
		if !pysdkSafe.MatchString(a) {
			t.Fatalf("the word %q of a command on %s would need quoting; choose paths without spaces", a, vm.alias)
		}
	}
	return []string{"ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10", vm.alias, strings.Join(argv, " ")}
}

// pysdkTry runs a tool mode of the driver with the base interpreter on the
// machine and decodes its last line into v.
func pysdkTry(t *testing.T, vm *pysdkVM, v any, args ...string) error {
	t.Helper()
	// Before --info the driver is found relative to the stage's parent; after
	// it every path is absolute, so the run does not depend on the stage.
	driver, dir := vm.rel+"/driver.py", filepath.Dir(vm.stage)
	if vm.root != "" {
		driver, dir = vm.path("driver.py"), os.TempDir()
	}
	out, errText, err := pysdkExec(t, pysdkToolWithin, dir, "", pysdkOver(t, vm, append([]string{vm.python, "-I", driver}, args...)...)...)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if err == nil {
		err = json.Unmarshal([]byte(lines[len(lines)-1]), v)
	}
	if err != nil {
		return fmt.Errorf("driver %s on %s: %v\n%s%s", args[0], vm.where(), err, out, errText)
	}
	return nil
}

// pysdkTool is pysdkTry failing the scenario.
func pysdkTool(t *testing.T, vm *pysdkVM, v any, args ...string) {
	t.Helper()
	if err := pysdkTry(t, vm, v, args...); err != nil {
		t.Fatal(err)
	}
}

// pysdkStage writes the driver and the empty home and workspace into a new
// folder under dir that pysdkShip copies to the machine behind alias.
func pysdkStage(t *testing.T, dir, alias, python string) *pysdkVM {
	t.Helper()
	vm := &pysdkVM{alias: alias, rel: acpMarker("dsh-pysdk"), python: python}
	vm.stage = filepath.Join(dir, vm.rel)
	files := map[string]string{"driver.py": pysdkDriver, "home/config/.keep": "", "workspace/.keep": "", "wheels/.keep": ""}
	for name, text := range files {
		path := filepath.Join(vm.stage, filepath.FromSlash(name))
		if os.MkdirAll(filepath.Dir(path), 0o755) != nil || os.WriteFile(path, []byte(text), 0o644) != nil {
			t.Fatalf("cannot stage %s", path)
		}
	}
	return vm
}

// pysdkShip copies the staged folder to the machine, reads where it landed and
// what the machine is, and registers the cleanup there on owner: every process
// whose command line holds the folder (the driver, the environments'
// interpreters, the bundled dsh and the marked commands all run from it) is
// killed with its tree, then the folder is removed. A scenario passes its
// *scenario.S as owner: the cleanup then runs on the scenario's stack, before
// the scenario's temporary folders (the stage among them) are removed and
// before its row is written, so a failed cleanup fails the row. The cleanup is
// registered before the copy: if the copy or --info fails part way, the folder
// is removed by its relative path instead (see pysdkUnship).
func pysdkShip(t *testing.T, owner testing.TB, vm *pysdkVM) {
	t.Helper()
	owner.Cleanup(func() {
		if vm.root == "" {
			if err := pysdkUnship(t, vm); err != nil {
				owner.Errorf("removing %s on %s after a failed copy: %v", vm.rel, vm.where(), err)
			}
			return
		}
		var reaped struct{ Killed []int }
		if err := pysdkTry(t, vm, &reaped, "--reap", vm.root); err != nil {
			owner.Errorf("reaping the scenario's processes: %v", err)
		} else if len(reaped.Killed) > 0 {
			owner.Logf("killed processes left on %s: %v", vm.where(), reaped.Killed)
		}
		var rm struct{ Removed bool }
		if err := pysdkTry(t, vm, &rm, "--rmtree", vm.root); err != nil || !rm.Removed {
			owner.Errorf("removing %s on %s: %v", vm.root, vm.where(), err)
		}
	})
	if vm.alias != "" {
		if out, errText, err := pysdkExec(t, pysdkCopyWithin, filepath.Dir(vm.stage), "", "scp", "-B", "-q", "-r", vm.rel, vm.alias+":"+vm.rel); err != nil {
			t.Fatalf("copying %s to %s: %v\n%s%s", vm.stage, vm.alias, err, out, errText)
		}
	}
	var info struct{ Platform, Machine, Root string }
	pysdkTool(t, vm, &info, "--info", vm.rel)
	vm.root, vm.windows = info.Root, info.Platform == "win32"
	vm.goos = map[string]string{"linux": "linux", "darwin": "darwin", "win32": "windows"}[info.Platform]
	switch m := strings.ToLower(info.Machine); m {
	case "x86_64", "amd64":
		vm.goarch = "amd64"
	case "aarch64", "arm64":
		vm.goarch = "arm64"
	default:
		vm.goarch = m
	}
}

// pysdkUnship removes the folder at vm.rel on the machine when pysdkShip did
// not learn where it landed (the copy or --info failed). Nothing has run from
// it yet, so there is nothing to reap. The driver may not have been copied and
// the platform is unknown, so it tries the driver's --rmtree, then a POSIX
// shell, then cmd, and succeeds only when one of them reports the folder gone.
func pysdkUnship(t *testing.T, vm *pysdkVM) error {
	t.Helper()
	var rm struct{ Removed bool }
	err := pysdkTry(t, vm, &rm, "--rmtree", vm.rel)
	if err == nil && rm.Removed {
		return nil
	}
	if vm.alias == "" {
		return fmt.Errorf("driver --rmtree: %v (removed %v)", err, rm.Removed)
	}
	errs := []string{fmt.Sprintf("driver --rmtree: %v (removed %v)", err, rm.Removed)}
	if !pysdkSafe.MatchString(vm.rel) {
		return fmt.Errorf("%s: the folder %q would need quoting", errs[0], vm.rel)
	}
	// Built here rather than through pysdkOver: the shell operators are not
	// words pysdkOver accepts, and a cleanup must not t.Fatal.
	for _, line := range []string{
		"rm -rf " + vm.rel + " && test ! -e " + vm.rel,
		"rmdir /s /q " + vm.rel + " & if exist " + vm.rel + " exit 1",
	} {
		argv := []string{"ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10", vm.alias, line}
		out, errText, err := pysdkExec(t, pysdkToolWithin, os.TempDir(), "", argv...)
		if err == nil {
			return nil
		}
		errs = append(errs, fmt.Sprintf("%s: %v\n%s%s", line, err, out, errText))
	}
	return errors.New(strings.Join(errs, "\n"))
}

// pysdkPut writes data at sub ("/"-separated) in the staged folder and copies
// it to the same place on the machine.
func pysdkPut(t *testing.T, vm *pysdkVM, sub string, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(vm.stage, filepath.FromSlash(sub)), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if vm.alias == "" {
		return
	}
	if out, errText, err := pysdkExec(t, pysdkCopyWithin, filepath.Dir(vm.stage), "", "scp", "-B", "-q", vm.rel+"/"+sub, vm.alias+":"+vm.rel+"/"+sub); err != nil {
		t.Fatalf("copying %s to %s: %v\n%s%s", sub, vm.alias, err, out, errText)
	}
}

// pysdkSetup prepares a PYSDK scenario on this lane's clean machine: the
// release is downloaded and checked on the controller, copied there with the
// driver, checked again there (the SHA-256 the machine computes for each wheel
// must equal SHA256SUMS) and recorded. It returns the machine, the local wheel
// folder and the wheels by name.
func pysdkSetup(t *testing.T, s *scenario.S) (*pysdkVM, string, map[string]string) {
	t.Helper()
	pythons := needList(t, "DSH_SCENARIO_PYSDK_PYTHON", "the supported interpreters on the clean machine, oldest first")
	vm := pysdkStage(t, s.TempDir(), need(t, pysdkVMEnv(), "the OpenSSH alias of this lane's E7 clean machine"), pythons[0])
	local := filepath.Join(vm.stage, "wheels")
	tag, wheels := pysdkRelease(t, local)
	pysdkShip(t, s, vm)
	var there struct{ Sums map[string]string }
	pysdkTool(t, vm, &there, "--sums", vm.path("wheels"))
	if !maps.Equal(there.Sums, wheels) {
		t.Fatalf("the wheels on %s differ from the release's SHA256SUMS:\nthere %v\nlisted %v", vm.where(), there.Sums, wheels)
	}
	pysdkRecord(t, tag, vm.where(), there.Sums)
	return vm, local, wheels
}

// pysdkRelease downloads every wheel and SHA256SUMS of the draft release
// DSH_SCENARIO_PYSDK_RELEASE names into dir and checks each wheel's SHA-256
// against the file. It returns the release's tag and the wheels by name.
func pysdkRelease(t *testing.T, dir string) (string, map[string]string) {
	t.Helper()
	var rel struct{ Repo, Tag string }
	connectInput(t, "DSH_SCENARIO_PYSDK_RELEASE", &rel, func() bool {
		return strings.Count(rel.Repo, "/") == 1 && strings.HasPrefix(rel.Tag, "dsh-acceptance-v")
	})
	if out, errText, err := pysdkExec(t, pysdkCopyWithin, dir, "", "gh", "release", "download", rel.Tag, "--repo", rel.Repo, "--pattern", "*.whl", "--pattern", "SHA256SUMS", "--dir", dir); err != nil {
		t.Fatalf("gh release download %s: %v\n%s%s", rel.Tag, err, out, errText)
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
	return rel.Tag, wheels
}

// pysdkRecord records each wheel's file name and SHA-256 as the clean machine
// computed them, in the log and in the file DSH_SCENARIO_PYSDK_RECORD names
// (M4-C-12), one "<tag> <machine> <file name> <sha256>" line each.
func pysdkRecord(t *testing.T, tag, where string, wheels map[string]string) {
	t.Helper()
	var record strings.Builder
	for _, name := range slices.Sorted(maps.Keys(wheels)) {
		t.Logf("wheel %s sha256 %s on %s", name, wheels[name], where)
		record.WriteString(tag + " " + where + " " + name + " " + wheels[name] + "\n")
	}
	f, err := os.OpenFile(need(t, "DSH_SCENARIO_PYSDK_RECORD", "the file the run's wheel names and SHA-256 are appended to"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(record.String()); err != nil {
		t.Fatal(err)
	}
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

// pysdkTarget is the platform tag of the wheel a machine of goos/goarch must
// install; any other platform gets the pure wheel.
func pysdkTarget(goos, goarch string) string {
	if tag, ok := pysdkTargets[goos+"/"+goarch]; ok {
		return tag
	}
	return "any"
}

// pysdkInstall creates a new environment on the machine for python with
// installer ("pip" or "uv") and installs dsh_sdk by name from the copied wheel
// folder with no index, as a user would. It returns the environment's
// interpreter, its script folder and the environment; a failing install fails
// the scenario with the installer's log.
func pysdkInstall(t *testing.T, vm *pysdkVM, installer, python string) (string, string, string) {
	t.Helper()
	vm.runs++
	venv := vm.path(fmt.Sprintf("venv-%s-%d", installer, vm.runs))
	scripts, exe := venv+"/bin", "python"
	if vm.windows {
		scripts, exe = venv+`\Scripts`, "python.exe"
	}
	py, wheels := scripts+vm.sep()+exe, vm.path("wheels")
	steps := [][]string{{python, "-I", "-m", "venv", venv}, {py, "-I", "-m", "pip", "install", "--no-index", "--find-links", wheels, "dsh_sdk"}}
	if installer == "uv" {
		steps = [][]string{{"uv", "venv", "--python", python, venv}, {"uv", "pip", "install", "--python", py, "--no-index", "--find-links", wheels, "dsh_sdk"}}
	}
	for _, argv := range steps {
		if out, errText, err := pysdkExec(t, pysdkInstallWithin, filepath.Dir(vm.stage), "", pysdkOver(t, vm, argv...)...); err != nil {
			t.Fatalf("%s on %s: %v\ninstaller log:\n%s%s", strings.Join(argv, " "), vm.where(), err, out, errText)
		}
	}
	return py, scripts, venv
}

// pysdkHome puts the operator's layer, over the machine's workspace, as the
// home's user layer: the SDK starts `dsh --home H --profile sdk` with no --layer.
func pysdkHome(t *testing.T, vm *pysdkVM) {
	t.Helper()
	layer := layerInput(t, "DSH_SCENARIO_PYSDK_LAYER", "a layer keying a real route from DSH_OWNER_RUNTIME_KEY as the default model, over {workspace}",
		map[string]string{"workspace": vm.path("workspace"), "home": vm.path("home")})
	pysdkPut(t, vm, "home/config/layer.yml", []byte(layer))
}

// pysdkSleep is the prompt starting a long command marked with marker on the
// machine: the driver's own --sleep, so the running process carries the
// marker on its command line on either OS (a shell's sleep would not).
func pysdkSleep(vm *pysdkVM, py, marker string) string {
	return "Use your shell tool to run exactly this command and wait for it: " + py + " -I " + vm.path("driver.py") + " --sleep 300 " + marker
}

// pysdkConfig puts the driver's JSON input for mode on the machine and returns
// its path there.
func pysdkConfig(t *testing.T, vm *pysdkVM, mode string, cfg map[string]any) string {
	t.Helper()
	vm.runs++
	cfg["mode"] = mode
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("input-%s-%d.json", mode, vm.runs)
	pysdkPut(t, vm, name, data)
	return vm.path(name)
}

// pysdkSecret is the driver's first input line: the variables of env, sent on
// its standard input so no key reaches a command line or a file there.
func pysdkSecret(env []string) string {
	vars := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		vars[k] = v
	}
	data, _ := json.Marshal(vars)
	return string(data) + "\n"
}

// pysdkDrive runs the driver in mode on the machine to its end within the
// bound and returns its lines; a failed or late run fails the scenario with
// what it printed.
func pysdkDrive(t *testing.T, vm *pysdkVM, py, mode string, within time.Duration, cfg map[string]any, env ...string) []pysdkLine {
	t.Helper()
	in := pysdkConfig(t, vm, mode, cfg)
	out, errText, err := pysdkExec(t, within, filepath.Dir(vm.stage), pysdkSecret(env), pysdkOver(t, vm, py, "-I", vm.path("driver.py"), in)...)
	lines, perr := pysdkParse(out)
	if err != nil || perr != nil {
		t.Fatalf("driver %s on %s: %v %v\nprinted:\n%s\nstandard error:\n%s", mode, vm.where(), err, perr, out, errText)
	}
	return lines
}

// pysdkStream starts the driver in mode on the machine and returns its lines
// as they come. The local end is killed at cleanup; what runs on the machine
// is reaped by pysdkShip's cleanup.
func pysdkStream(t *testing.T, vm *pysdkVM, py, mode string, cfg map[string]any, env ...string) <-chan pysdkLine {
	t.Helper()
	in := pysdkConfig(t, vm, mode, cfg)
	argv := pysdkOver(t, vm, py, "-I", vm.path("driver.py"), in)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir, cmd.Stdin, cmd.Stderr, cmd.WaitDelay = filepath.Dir(vm.stage), strings.NewReader(pysdkSecret(env)), os.Stderr, 5*time.Second
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("driver %s did not start: %v", mode, err)
	}
	lines := make(chan pysdkLine, 16)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer close(lines)
		sc := bufio.NewScanner(out)
		sc.Buffer(nil, 16<<20)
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

// pysdkNext is the next line of step from lines within d. A driver that gave
// up waiting for its marked command to run fails the scenario.
func pysdkNext(t *testing.T, lines <-chan pysdkLine, step string, d time.Duration) pysdkLine {
	t.Helper()
	deadline := time.After(d)
	for {
		select {
		case l, ok := <-lines:
			switch {
			case !ok:
				t.Fatalf("the driver ended without a %q line", step)
			case l.Step == step:
				return l
			case l.Step == "not-started":
				t.Fatalf("no %q: the marked command was never seen running (its tool/call in the history: %v)", step, l.Called)
			}
		case <-deadline:
			t.Fatalf("no %q line from the driver within %s", step, d)
		}
	}
}

// pysdkProc is one process on the machine.
type pysdkProc struct {
	Pid, Ppid int
	Cmd       string
}

// pysdkPs lists the machine's processes.
func pysdkPs(t *testing.T, vm *pysdkVM) []pysdkProc {
	t.Helper()
	var got struct{ Procs []pysdkProc }
	pysdkTool(t, vm, &got, "--ps")
	return got.Procs
}

// pysdkTreeOf is every descendant of pid in procs.
func pysdkTreeOf(procs []pysdkProc, pid int) []int {
	seen, out := map[int]bool{pid: true}, []int{}
	for grew := true; grew; {
		grew = false
		for _, p := range procs {
			if seen[p.Ppid] && !seen[p.Pid] {
				seen[p.Pid], grew = true, true
				out = append(out, p.Pid)
			}
		}
	}
	return out
}

// pysdkLeft is every process on the machine whose command line holds needle.
func pysdkLeft(t *testing.T, vm *pysdkVM, needle string) map[int]string {
	t.Helper()
	left := map[int]string{}
	for _, p := range pysdkPs(t, vm) {
		if strings.Contains(p.Cmd, needle) {
			left[p.Pid] = p.Cmd
		}
	}
	return left
}

// pysdkGone fails the scenario when one of pids still runs on the machine
// after within.
func pysdkGone(t *testing.T, vm *pysdkVM, pids []int, what string, within time.Duration) {
	t.Helper()
	var left []int
	if !pollUntil(within, time.Second, func() bool {
		alive := map[int]bool{}
		for _, p := range pysdkPs(t, vm) {
			alive[p.Pid] = true
		}
		left = slices.DeleteFunc(slices.Clone(pids), func(p int) bool { return !alive[p] })
		return len(left) == 0
	}) {
		t.Errorf("%s on %s: %v still run %s later", what, vm.where(), left, within)
	}
}

// pysdkKill kills pid on the machine.
func pysdkKill(t *testing.T, vm *pysdkVM, pid int) {
	t.Helper()
	var got struct{ Killed []int }
	pysdkTool(t, vm, &got, "--kill", strconv.Itoa(pid))
	if !slices.Contains(got.Killed, pid) {
		t.Fatalf("could not kill pid %d on %s", pid, vm.where())
	}
}

// pysdkRunning checks the driver's ready line: the marked command runs as a
// process of the host's tree, so a kill now meets a running command.
func pysdkRunning(t *testing.T, vm *pysdkVM, ready pysdkLine, what string) []int {
	t.Helper()
	tree := pysdkTreeOf(pysdkPs(t, vm), ready.Pid)
	if ready.Child == 0 || !slices.Contains(tree, ready.Child) {
		t.Fatalf("%s: the marked command (pid %d) is not a running process of the host %d (its tree %v)", what, ready.Child, ready.Pid, tree)
	}
	return tree
}

// pysdkInside reports whether path p lies under dir, on a machine with
// Windows paths or not.
func pysdkInside(windows bool, p, dir string) bool {
	norm := func(s string) string {
		s = strings.TrimRight(strings.ReplaceAll(s, `\`, "/"), "/")
		if windows {
			s = strings.ToLower(s)
		}
		return s
	}
	return dir != "" && strings.HasPrefix(norm(p), norm(dir)+"/")
}

// pysdkIdentity checks step 2 of DH-E-PYSDK-1: dsh_sdk came from the new
// environment and not a checkout, runtime_path() is inside it, verify_runtime()
// passed and the handshake's build equals the wheel's version (the build the
// SDK resolved with --version when the wire serverInfo names none).
func pysdkIdentity(t *testing.T, vm *pysdkVM, id pysdkLine, venv string) {
	t.Helper()
	pkg := id.File[:max(strings.LastIndexAny(id.File, `/\`), 0)]
	if !pysdkInside(vm.windows, id.File, venv) || strings.Contains(strings.ReplaceAll(id.File, `\`, "/"), "src/sdk/python") {
		t.Errorf("dsh_sdk was imported from %s, not from the environment %s", id.File, venv)
	}
	if !pysdkInside(vm.windows, id.Runtime, pkg) {
		t.Errorf("runtime_path() is %s, outside the installed package %s", id.Runtime, pkg)
	}
	if !id.Verified || id.Version == "" {
		t.Errorf("verify_runtime() failed: %s", id.Error)
	}
	if strings.TrimPrefix(id.Handshake, "v") != strings.TrimPrefix(id.Version, "v") {
		t.Errorf("the handshake reports build %q, the wheel is %q", id.Handshake, id.Version)
	}
}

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
// Given the acceptance wheels of the draft release (downloaded and checked
// against its SHA256SUMS on the controller, copied to this lane's E7 clean
// machine, checked there again and recorded), a new environment there on the
// oldest supported Python with PYTHONPATH unset, the owner's key (sent on the
// driver's standard input), a new home holding the operator's layer and a new
// workspace,
// When pip installs dsh_sdk there from the wheel folder with no index, the
// driver checks the identity, asks for a file through the shell with an
// allow-once handler, starts a long marked command, waits until it runs as a
// process and cancels it, closes, starts a new Harness on the home, resumes,
// reads the history and asks for the file back,
// Then the identity holds before any prompt; the handler was called, the file
// holds the content and the run completed; the command ran and the cancelled
// run ended aborted within pysdkCancel; no dsh process or child remains after
// close; the history holds every event of both runs once and in order; the
// answer holds the content.
// Cleanup: every process of the scenario's folder on the machine is killed
// with its tree and the folder is removed.
//
// Inputs: DSH_CLEAN_VM_WSL (Linux lane) or DSH_CLEAN_VM_WIN (Windows lane);
// DSH_OWNER_RUNTIME_KEY; DSH_SCENARIO_PYSDK_LAYER (over {workspace});
// DSH_SCENARIO_PYSDK_RELEASE, JSON {repo, tag}; DSH_SCENARIO_PYSDK_PYTHON,
// interpreters on the machine oldest first, ";"-separated;
// DSH_SCENARIO_PYSDK_RECORD.
//
//dsh:scenario DH-E-PYSDK-1
func TestInstalledWheelDrivesApprovalCancelResume(t *testing.T) {
	scenario.Run(t, "DH-E-PYSDK-1", scenario.Needs{
		OS: []string{"linux", "windows"}, Programs: []string{"gh", "ssh", "scp"}, Deadline: 45 * time.Minute,
		Env: []string{pysdkVMEnv(), "DSH_OWNER_RUNTIME_KEY", "DSH_SCENARIO_PYSDK_LAYER", "DSH_SCENARIO_PYSDK_RELEASE", "DSH_SCENARIO_PYSDK_PYTHON", "DSH_SCENARIO_PYSDK_RECORD"},
	}, func(s *scenario.S) {
		vm, _, _ := pysdkSetup(t, s)
		py, _, venv := pysdkInstall(t, vm, "pip", vm.python)
		pysdkHome(t, vm)
		file, content, marker := vm.path("workspace", "pysdk1.txt"), acpMarker("pysdk1"), acpMarker("pysdk1-sleep")
		lines := pysdkDrive(t, vm, py, "pysdk1", 3*acpWithin+pysdkCancel+pysdkShortWithin, map[string]any{
			"home": vm.path("home"), "workspace": vm.path("workspace"), "within": acpWithin.Seconds(), "cancel_within": pysdkCancel.Seconds(),
			"marker": marker, "file": file,
			"write": "Use your shell tool to write exactly this text, and nothing else, to the file " + file + ": " + content,
			"sleep": pysdkSleep(vm, py, marker),
			"read":  "Read the file " + file + " and reply with its content exactly.",
		}, acpOwnerKey(t)...)
		pysdkIdentity(t, vm, pysdkStep(t, lines, "identity"), venv)
		w := pysdkStep(t, lines, "write")
		if w.Asked < 1 || w.Finish != "completed" || strings.TrimSpace(w.Holds) != content {
			t.Errorf("write: handler called %d times, finish %q, the file holds %q, want %q", w.Asked, w.Finish, w.Holds, content)
		}
		c := pysdkStep(t, lines, "cancel")
		if c.Child == 0 || c.Finish != "aborted" || c.Seconds > pysdkCancel.Seconds() {
			t.Errorf("cancel: the command ran as pid %d, finish %q after %.1fs, want a running command aborted within %s", c.Child, c.Finish, c.Seconds, pysdkCancel)
		}
		pysdkStep(t, lines, "closed")
		for _, needle := range []string{vm.path("home"), marker} {
			if left := pysdkLeft(t, vm, needle); len(left) > 0 {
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
// lane's E7 clean machine (one row of the target table, or the platform with
// no wheel).
//
// Given every wheel of the draft release copied to the machine (checked on the
// controller and there, and recorded), the oldest and newest supported Python
// and the pip and uv installers there,
// When each installer installs dsh_sdk by name from the folder into a new
// environment for each interpreter, and the driver reports the chosen wheel,
// `dsh --version` runs through the console command, verify_runtime() and a
// handshake run, and one byte of the binary is flipped before verify_runtime()
// runs again,
// Then the chosen wheel is the table's for the machine's platform; the console
// prints the bundled version; verify passes and the handshake reports it; the
// binary's SHA-256 there equals the binary in the verified wheel; after the
// flip verify fails naming the file. On a platform with no wheel the pure
// wheel is chosen and start() raises RuntimeNotFoundError naming dsh_bin.
// Cleanup: as DH-E-PYSDK-1.
//
// Inputs: DSH_CLEAN_VM_WSL or DSH_CLEAN_VM_WIN; DSH_SCENARIO_PYSDK_RELEASE;
// DSH_SCENARIO_PYSDK_PYTHON (oldest first, newest last);
// DSH_SCENARIO_PYSDK_RECORD.
//
//dsh:scenario DH-E-PYSDK-2
func TestInstallersChooseAndVerifyWheel(t *testing.T) {
	scenario.Run(t, "DH-E-PYSDK-2", scenario.Needs{
		OS: []string{"linux", "windows"}, Programs: []string{"gh", "ssh", "scp"}, Deadline: 30 * time.Minute,
		Env: []string{pysdkVMEnv(), "DSH_SCENARIO_PYSDK_RELEASE", "DSH_SCENARIO_PYSDK_PYTHON", "DSH_SCENARIO_PYSDK_RECORD"},
	}, func(s *scenario.S) {
		vm, local, sums := pysdkSetup(t, s)
		pythons := needList(t, "DSH_SCENARIO_PYSDK_PYTHON", "the supported interpreters on the clean machine, oldest first")
		if len(pythons) < 2 {
			t.Fatalf("DSH_SCENARIO_PYSDK_PYTHON names %d interpreters, want the oldest and the newest", len(pythons))
		}
		target, want := pysdkTarget(vm.goos, vm.goarch), ""
		for name := range sums {
			if strings.HasSuffix(name, "-py3-none-"+target+".whl") {
				want = name
			}
		}
		if want == "" {
			t.Fatalf("the release has no wheel for %s", target)
		}
		dsh := "dsh"
		if vm.windows {
			dsh = "dsh.exe"
		}
		for _, installer := range []string{"pip", "uv"} {
			for _, python := range []string{pythons[0], pythons[len(pythons)-1]} {
				what := installer + " with " + python + " on " + vm.where()
				py, scripts, _ := pysdkInstall(t, vm, installer, python)
				vm.runs++
				cfg := map[string]any{"home": vm.path(fmt.Sprintf("home-%d", vm.runs)), "workspace": vm.path("workspace")}
				id := pysdkStep(t, pysdkDrive(t, vm, py, "identity", pysdkShortWithin, cfg), "identity")
				if chosen, err := pysdkChosen(id); err != nil || chosen != want {
					t.Errorf("%s chose %q (%v), the table names %s", what, chosen, err, want)
				}
				if target == "any" {
					if !strings.HasPrefix(id.Start, "RuntimeNotFoundError") || !strings.Contains(id.Start, "dsh_bin") {
						t.Errorf("%s: start() on the pure wheel gave %q, want RuntimeNotFoundError naming dsh_bin", what, id.Start)
					}
					continue
				}
				out, errText, err := pysdkExec(t, pysdkToolWithin, filepath.Dir(vm.stage), "", pysdkOver(t, vm, scripts+vm.sep()+dsh, "--version")...)
				if f := strings.Fields(out); err != nil || len(f) < 2 || strings.TrimPrefix(f[1], "v") != strings.TrimPrefix(id.Version, "v") {
					t.Errorf("%s: dsh --version printed %q (%v %s), the wheel carries %q", what, out, err, errText, id.Version)
				}
				if !id.Verified || strings.TrimPrefix(id.Handshake, "v") != strings.TrimPrefix(id.Version, "v") {
					t.Errorf("%s: verify_runtime() %v (%s), handshake %q", what, id.Verified, id.Error, id.Handshake)
				}
				var there struct{ Sha string }
				pysdkTool(t, vm, &there, "--sha", id.Runtime)
				if inWheel := pysdkWheelBinary(t, filepath.Join(local, want), dsh); there.Sha != inWheel {
					t.Errorf("%s: the installed binary has sha256 %s, the verified wheel's %s", what, there.Sha, inWheel)
				}
				if f := pysdkStep(t, pysdkDrive(t, vm, py, "flip", pysdkShortWithin, cfg), "flip"); f.Error == "" || !strings.Contains(f.Error, f.Path) {
					t.Errorf("%s: verify_runtime() after the flip gave %q, want a failure naming %s", what, f.Error, f.Path)
				}
			}
		}
	})
}

// TestKilledHostAndClientLeaveHonestSession is the DH-E-PYSDK-3 scenario.
//
// Given the environment of DH-E-PYSDK-1 on the clean machine and a session
// whose marked sleeping command runs as a process of the host's tree (the
// driver waits for the process itself, not only its tool/call),
// When (A) the dsh process is killed from outside while run() waits, and (B)
// in a fresh session the Python process is killed while the host runs the
// command; after each a new client resumes the session,
// Then (A) run() raised TransportClosedError with the exit status and the
// standard-error tail, every handler pending then saw its cancellation and a
// further call failed the same way; (B) the host, the command and every other
// process of the host's tree end within acpGone and no process of the command
// remains; in both the resumed session closed the turn interrupted and
// answered the call not-started or outcome-unknown, called once.
// Cleanup: as DH-E-PYSDK-1.
//
// Inputs: as DH-E-PYSDK-1.
//
//dsh:scenario DH-E-PYSDK-3
func TestKilledHostAndClientLeaveHonestSession(t *testing.T) {
	scenario.Run(t, "DH-E-PYSDK-3", scenario.Needs{
		OS: []string{"linux", "windows"}, Programs: []string{"gh", "ssh", "scp"}, Deadline: 45 * time.Minute,
		Env: []string{pysdkVMEnv(), "DSH_OWNER_RUNTIME_KEY", "DSH_SCENARIO_PYSDK_LAYER", "DSH_SCENARIO_PYSDK_RELEASE", "DSH_SCENARIO_PYSDK_PYTHON", "DSH_SCENARIO_PYSDK_RECORD"},
	}, func(s *scenario.S) {
		vm, _, _ := pysdkSetup(t, s)
		py, _, _ := pysdkInstall(t, vm, "pip", vm.python)
		pysdkHome(t, vm)
		key := acpOwnerKey(t)
		cfg := func(marker string) map[string]any {
			return map[string]any{"home": vm.path("home"), "workspace": vm.path("workspace"), "within": acpWithin.Seconds(), "marker": marker, "sleep": pysdkSleep(vm, py, marker)}
		}
		markA, markB := acpMarker("pysdk3-a"), acpMarker("pysdk3-b")

		lines := pysdkStream(t, vm, py, "pysdk3a", cfg(markA), key...)
		ready := pysdkNext(t, lines, "ready", acpWithin+pysdkShortWithin)
		pysdkRunning(t, vm, ready, "case A")
		pysdkKill(t, vm, ready.Pid)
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
		pysdkHonest(t, pysdkStep(t, pysdkDrive(t, vm, py, "resume", pysdkShortWithin, cfgA, key...), "resumed").History, markA)

		lines = pysdkStream(t, vm, py, "pysdk3b", cfg(markB), key...)
		ready = pysdkNext(t, lines, "ready", acpWithin+pysdkShortWithin)
		tree := pysdkRunning(t, vm, ready, "case B")
		pysdkKill(t, vm, ready.Self)
		pysdkGone(t, vm, append(tree, ready.Pid), "case B: the host and its tree", acpGone)
		if left := pysdkLeft(t, vm, markB); len(left) > 0 {
			t.Errorf("case B: processes of the command remain: %v", left)
		}
		cfgB := cfg(markB)
		cfgB["session"] = ready.Session
		pysdkHonest(t, pysdkStep(t, pysdkDrive(t, vm, py, "resume", pysdkShortWithin, cfgB, key...), "resumed").History, markB)
	})
}

// pysdkLocal is a scenario folder on this machine for the driver's tool modes,
// with the local interpreter; the test skips without one.
func pysdkLocal(t *testing.T) *pysdkVM {
	t.Helper()
	for _, name := range []string{"python", "python3"} {
		if py, err := exec.LookPath(name); err == nil {
			if _, _, err := pysdkExec(t, 30*time.Second, t.TempDir(), "", py, "-c", "import sys; sys.exit(sys.version_info < (3, 9))"); err == nil {
				vm := pysdkStage(t, t.TempDir(), "", py)
				pysdkShip(t, t, vm)
				return vm
			}
		}
	}
	t.Skip("no Python 3.9+ on PATH")
	return nil
}

// TestPysdkReadinessNeedsRunningChild checks the driver's started(): a
// tool/call in the history alone is not ready and the wait ends at its bound;
// a running marked command is found by its process.
func TestPysdkReadinessNeedsRunningChild(t *testing.T) {
	vm := pysdkLocal(t)
	marker := acpMarker("ready")
	var got struct {
		Called  bool
		Child   int
		Seconds float64
	}
	pysdkTool(t, vm, &got, "--readiness", marker, "2")
	if !got.Called || got.Child != 0 || got.Seconds < 2 || got.Seconds > 30 {
		t.Fatalf("with only the tool/call: called %v, child %d after %.1fs; want called, no child, given up after 2s", got.Called, got.Child, got.Seconds)
	}
	cmd := exec.Command(vm.python, "-I", vm.path("driver.py"), "--sleep", "300", marker)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	pysdkTool(t, vm, &got, "--readiness", marker, "60")
	if mine := append(pysdkTreeOf(pysdkPs(t, vm), cmd.Process.Pid), cmd.Process.Pid); !got.Called || !slices.Contains(mine, got.Child) {
		t.Fatalf("with the command running as pid %d: called %v, child %d", cmd.Process.Pid, got.Called, got.Child)
	}
}

// TestPysdkBoundsAndReapsDriver checks that a driver run past its bound is
// killed and fails, and that the scenario's cleanup kills a process of its
// folder left running and removes the folder.
func TestPysdkBoundsAndReapsDriver(t *testing.T) {
	py := pysdkLocal(t).python
	at := time.Now()
	if _, _, err := pysdkExec(t, 2*time.Second, t.TempDir(), "", py, "-c", "import time; time.sleep(300)"); err == nil || time.Since(at) > time.Minute {
		t.Fatalf("a run past its 2s bound returned %v after %s; want an error soon after the bound", err, time.Since(at))
	}
	var stage string
	exited := make(chan error, 1)
	t.Run("scenario", func(t *testing.T) {
		var cmd *exec.Cmd
		// Registered first, so it runs after the reap it checks and kills
		// only what the reap left.
		t.Cleanup(func() {
			if cmd == nil || cmd.Process == nil {
				return
			}
			select {
			case <-exited:
			case <-time.After(acpGone):
				t.Errorf("the cleanup left pid %d running", cmd.Process.Pid)
				_ = cmd.Process.Kill()
			}
		})
		vm := pysdkLocal(t)
		stage = vm.stage
		cmd = exec.Command(vm.python, "-I", vm.path("driver.py"), "--sleep", "300", acpMarker("left"))
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		go func() { exited <- cmd.Wait() }()
	})
	if stage == "" {
		t.Skip("the scenario did not start its process")
	}
	if _, err := os.Stat(stage); !os.IsNotExist(err) {
		t.Errorf("the cleanup left the folder %s: %v", stage, err)
	}
}

// TestPysdkTeardownRunsInScenarioLifecycle checks the cleanup pysdkShip
// registers for a scenario: staged under s.TempDir() as pysdkSetup does, it
// kills the folder's process and removes the folder by the time scenario.Run
// returns, so before the scenario's temporary folders go and its row is written.
func TestPysdkTeardownRunsInScenarioLifecycle(t *testing.T) {
	t.Setenv(scenario.ReportEnv, "")
	py := pysdkLocal(t).python
	var stage string
	exited := make(chan error, 1)
	scenario.Run(t, "DH-E-PYSDK-TEARDOWN-CHECK", scenario.Needs{Deadline: 2 * time.Minute}, func(s *scenario.S) {
		vm := pysdkStage(t, s.TempDir(), "", py)
		pysdkShip(t, s, vm)
		stage = vm.stage
		cmd := exec.Command(vm.python, "-I", vm.path("driver.py"), "--sleep", "300", acpMarker("left"))
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill() })
		go func() { exited <- cmd.Wait() }()
	})
	if stage == "" {
		t.Fatal("the scenario did not start its process")
	}
	select {
	case <-exited:
	case <-time.After(acpGone):
		t.Errorf("scenario.Run returned with the folder's process still running")
	}
	if _, err := os.Stat(stage); !os.IsNotExist(err) {
		t.Errorf("scenario.Run returned with the folder %s left: %v", stage, err)
	}
}
