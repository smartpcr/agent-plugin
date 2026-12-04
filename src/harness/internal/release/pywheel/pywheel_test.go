package pywheel

import (
	"archive/zip"
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

var (
	moduleRoot = filepath.Join("..", "..", "..")
	sourcesDir = filepath.Join(moduleRoot, "..", "sdk", "python", "dsh_sdk")
)

// goBuild builds pkg (in dir) for goos/goarch into the test's temporary folder.
func goBuild(t *testing.T, dir, pkg, goos, goarch, version string) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "dsh")
	if goos == "windows" {
		out += ".exe"
	}
	args := []string{"build", "-trimpath", "-o", out}
	if version != "" {
		args = append(args, "-ldflags", "-s -w -X main.version="+version)
	}
	cmd := exec.Command("go", append(args, pkg)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch, "CGO_ENABLED=0", "GOFLAGS=")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build %s for %s/%s: %v\n%s", pkg, goos, goarch, err, b)
	}
	return out
}

// stub builds a tiny program for goos/goarch: enough for the header checks.
func stub(t *testing.T, goos, goarch string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range map[string]string{"go.mod": "module stub\n\ngo 1.22\n", "main.go": "package main\n\nfunc main() {}\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return goBuild(t, dir, ".", goos, goarch, "")
}

func target(t *testing.T, name string) Target {
	t.Helper()
	tg, err := Lookup(name)
	if err != nil {
		t.Fatal(err)
	}
	return tg
}

func write(t *testing.T, o Options) Result {
	t.Helper()
	if o.Sources == "" {
		o.Sources = sourcesDir
	}
	if o.OutDir == "" {
		o.OutDir = t.TempDir()
	}
	res, err := Write(o)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// Every release target has one row; a binary whose header names another operating
// system or CPU is refused; a macOS tag older than the binary's minimum is refused.
//
//dsh:test DH-T-PYSDK-11
func TestTargetTableAndHeaderChecks(t *testing.T) {
	seen := map[string]int{}
	for _, tg := range Targets {
		seen[tg.Name]++
	}
	for _, name := range []string{"linux_amd64", "linux_arm64", "darwin_amd64", "darwin_arm64", "windows_amd64", "windows_arm64", "any"} {
		if seen[name] != 1 {
			t.Errorf("target %s has %d rows, want 1", name, seen[name])
		}
	}
	linux := stub(t, "linux", "amd64")
	mac := stub(t, "darwin", "arm64")
	data := func(p string) []byte {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	if err := CheckBinary(target(t, "linux_amd64"), data(linux)); err != nil {
		t.Errorf("linux_amd64 refused its own binary: %v", err)
	}
	if err := CheckBinary(target(t, "darwin_arm64"), data(mac)); err != nil {
		t.Errorf("darwin_arm64 refused its own binary: %v", err)
	}
	for _, c := range []struct{ target, bin string }{{"linux_arm64", linux}, {"windows_amd64", linux}, {"darwin_amd64", mac}, {"linux_amd64", mac}} {
		if err := CheckBinary(target(t, c.target), data(c.bin)); err == nil {
			t.Errorf("%s accepted %s", c.target, c.bin)
		}
	}
	old := target(t, "darwin_arm64")
	old.MacMin = [2]int{10, 9}
	if err := CheckBinary(old, data(mac)); err == nil || !strings.Contains(err.Error(), "promises macOS 10.9") {
		t.Errorf("a macOS 10.9 tag on a newer binary: %v", err)
	}
	_, err := Write(Options{Target: target(t, "windows_amd64"), Version: "1.0.0", Binary: linux, Sources: sourcesDir, OutDir: t.TempDir()})
	if err == nil {
		t.Error("Write put a Linux binary into the Windows wheel")
	}
}

// A binary built with the testhook tag is refused, alone or among other tags,
// and Write puts none into a wheel; a binary without build information is refused.
func TestCheckBinaryRefusesTestHookBuilds(t *testing.T) {
	for _, tags := range []string{"testhook", "e2e,testhook"} {
		bin := taggedStub(t, tags)
		data, err := os.ReadFile(bin)
		if err != nil {
			t.Fatal(err)
		}
		if err := CheckBinary(target(t, "linux_amd64"), data); err == nil || !strings.Contains(err.Error(), "built with the testhook tag") {
			t.Errorf("-tags %s: CheckBinary = %v, want the testhook tag refused", tags, err)
		}
		if _, err := Write(Options{Target: target(t, "linux_amd64"), Version: "1.0.0", Binary: bin, Sources: sourcesDir, OutDir: t.TempDir()}); err == nil {
			t.Errorf("-tags %s: Write put a testhook binary into a wheel", tags)
		}
	}
	data, err := os.ReadFile(taggedStub(t, "e2e"))
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckBinary(target(t, "linux_amd64"), data); err != nil {
		t.Errorf("-tags e2e: CheckBinary = %v, want it accepted", err)
	}
	if err := checkReleaseTags(target(t, "linux_amd64"), []byte("\x7fELF not go")); err == nil {
		t.Error("checkReleaseTags accepted a binary without build information")
	}
}

// taggedStub builds the stub for linux/amd64 with -tags tags.
func taggedStub(t *testing.T, tags string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range map[string]string{"go.mod": "module stub\n\ngo 1.22\n", "main.go": "package main\n\nfunc main() {}\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(t.TempDir(), "dsh")
	cmd := exec.Command("go", "build", "-trimpath", "-tags", tags, "-ldflags", "-s -w", "-o", out, ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0", "GOFLAGS=", "GOWORK=off")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build -tags %s: %v\n%s", tags, err, b)
	}
	return out
}

// For a target the wheel has the expected name and tags, exactly one binary with its
// executable bit, a RECORD matching the files and metadata without dependencies;
// the same inputs give the same bytes; the pure wheel carries no binary; an invalid
// version and a wheel over the size limit are refused.
//
//dsh:test DH-T-PYSDK-10, DH-T-PYSDK-9
func TestWheelContentsAndDeterminism(t *testing.T) {
	bin := stub(t, "linux", "amd64")
	lin := target(t, "linux_amd64")
	a := write(t, Options{Target: lin, Version: "v1.2.3-rc.4", Binary: bin})
	b := write(t, Options{Target: lin, Version: "v1.2.3-rc.4", Binary: bin})
	if a.SHA256 != b.SHA256 {
		t.Errorf("two runs on the same inputs differ: %s vs %s", a.SHA256, b.SHA256)
	}
	if want := "dsh_sdk-1.2.3rc4-py3-none-manylinux_2_17_x86_64.manylinux2014_x86_64.musllinux_1_1_x86_64.whl"; filepath.Base(a.Path) != want {
		t.Errorf("wheel name %s, want %s", filepath.Base(a.Path), want)
	}
	files := entries(t, a.Path)
	meta := string(files["dsh_sdk-1.2.3rc4.dist-info/METADATA"])
	if !strings.Contains(meta, "Version: 1.2.3rc4\n") || strings.Contains(meta, "Requires-Dist") {
		t.Errorf("METADATA:\n%s", meta)
	}
	if w := string(files["dsh_sdk-1.2.3rc4.dist-info/WHEEL"]); !strings.Contains(w, "Tag: py3-none-musllinux_1_1_x86_64\n") || !strings.Contains(w, "Root-Is-Purelib: false") {
		t.Errorf("WHEEL:\n%s", w)
	}
	if !strings.Contains(string(files["dsh_sdk/_bin/manifest.json"]), `"version": "1.2.3-rc.4"`) {
		t.Errorf("manifest: %s", files["dsh_sdk/_bin/manifest.json"])
	}

	pure := write(t, Options{Target: target(t, "any"), Version: "1.2.3"})
	for name := range entries(t, pure.Path) {
		if !strings.HasSuffix(name, ".py") && !strings.Contains(name, ".dist-info/") || strings.Contains(name, "office") {
			t.Errorf("the pure wheel carries %s", name)
		}
	}

	if _, err := Write(Options{Target: lin, Version: "1.2", Binary: bin, Sources: sourcesDir, OutDir: t.TempDir()}); err != nil {
		t.Errorf("1.2 is a valid Python version: %v", err)
	}
	if _, err := Write(Options{Target: lin, Version: "1.2.3-SNAPSHOT-abc", Binary: bin, Sources: sourcesDir, OutDir: t.TempDir()}); err == nil {
		t.Error("an invalid version was accepted")
	}
	saved := MaxBytes
	MaxBytes = 1024
	defer func() { MaxBytes = saved }()
	if _, err := Write(Options{Target: lin, Version: "1.2.3", Binary: bin, Sources: sourcesDir, OutDir: t.TempDir()}); err == nil || !strings.Contains(err.Error(), "index limit") {
		t.Errorf("a wheel over the size limit: %v", err)
	}
}

// Verify refuses a wheel with an extra file, a changed file or a binary without its
// executable bit.
//
//dsh:test DH-T-PYSDK-10
func TestVerifyRefusesTamperedWheels(t *testing.T) {
	lin := target(t, "linux_amd64")
	good := write(t, Options{Target: lin, Version: "1.0.0", Binary: stub(t, "linux", "amd64")})
	files := entries(t, good.Path)
	for name, change := range map[string]func(map[string][]byte, map[string]os.FileMode){
		"extra":   func(f map[string][]byte, _ map[string]os.FileMode) { f["dsh_sdk/extra.txt"] = []byte("x") },
		"changed": func(f map[string][]byte, _ map[string]os.FileMode) { f["dsh_sdk/client.py"] = []byte("x") },
		"noexec":  func(_ map[string][]byte, m map[string]os.FileMode) { m["dsh_sdk/_bin/dsh"] = 0o644 },
	} {
		f, m := map[string][]byte{}, map[string]os.FileMode{}
		for k, v := range files {
			f[k], m[k] = v, 0o644
		}
		m["dsh_sdk/_bin/dsh"] = 0o755
		change(f, m)
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		for k, v := range f {
			h := &zip.FileHeader{Name: k}
			h.SetMode(m[k])
			w, _ := zw.CreateHeader(h)
			_, _ = w.Write(v)
		}
		_ = zw.Close()
		p := filepath.Join(t.TempDir(), "x.whl")
		if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := Verify(p, lin); err == nil {
			t.Errorf("%s: Verify accepted the wheel", name)
		}
	}
}

func entries(t *testing.T, p string) map[string][]byte {
	t.Helper()
	zr, err := zip.OpenReader(p)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	out := map[string][]byte{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		_, _ = b.ReadFrom(rc)
		rc.Close()
		out[f.Name] = b.Bytes()
	}
	return out
}

// Given a wheel built by this writer into t.TempDir(), when it is installed with
// pip into a temporary venv and verify_runtime() runs, then the bundled dsh reports
// the build version and the dsh console command runs it. A missing interpreter or
// pip fails the row.
//
//dsh:test DH-T-PYSDK-12
func TestWheelInstallsAndRunsOnLanePython(t *testing.T) {
	python := os.Getenv("DSH_PYTHON")
	if python == "" {
		python = "python"
		if _, err := exec.LookPath(python); err != nil {
			python = "python3"
		}
	}
	if out, err := exec.Command(python, "-m", "pip", "--version").CombinedOutput(); err != nil {
		t.Fatalf("preflight %s -m pip --version: %v\n%s (install CPython 3.10+ with pip or set DSH_PYTHON)", python, err, out)
	}
	tg, err := Lookup(runtime.GOOS + "_" + runtime.GOARCH)
	if err != nil {
		t.Fatal(err)
	}
	const version = "9.8.7"
	trackInputs(t)
	bin := goBuild(t, moduleRoot, "./cmd/dsh", runtime.GOOS, runtime.GOARCH, version)
	whl := write(t, Options{Target: tg, Version: version, Binary: bin})

	venv := filepath.Join(t.TempDir(), "venv")
	run := func(name string, args ...string) string {
		t.Helper()
		cmd := exec.Command(name, args...)
		cmd.Dir = t.TempDir()
		cmd.Env = append(os.Environ(), "PYTHONDONTWRITEBYTECODE=1", "PIP_DISABLE_PIP_VERSION_CHECK=1", "DSH_BIN=")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v: %v\n%s", name, args, err, out)
		}
		return string(out)
	}
	run(python, "-m", "venv", venv)
	scripts, exe := filepath.Join(venv, "bin"), ""
	if runtime.GOOS == "windows" {
		scripts, exe = filepath.Join(venv, "Scripts"), ".exe"
	}
	vpy := filepath.Join(scripts, "python"+exe)
	run(vpy, "-m", "pip", "install", "--no-index", "--no-deps", whl.Path)
	got := run(vpy, "-c", "import dsh_sdk; rt = dsh_sdk.verify_runtime(); print(rt.version, rt.bundled)")
	if strings.TrimSpace(got) != version+" True" {
		t.Errorf("verify_runtime() in the venv printed %q, want %q", got, version+" True")
	}
	if out := run(filepath.Join(scripts, "dsh"+exe), "--version"); !strings.HasPrefix(out, "dsh "+version+" (") {
		t.Errorf("the dsh console command printed %q", out)
	}
}
