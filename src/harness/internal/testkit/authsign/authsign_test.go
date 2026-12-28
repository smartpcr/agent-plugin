package authsign

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

func TestMain(m *testing.M) { subprocesstest.Main(m) }

const (
	thumb = "0123456789abcdef0123456789ABCDEF01234567"
	tool  = `C:\sdk\signtool.exe`
)

// fake answers the certificate-store and signature scripts with store and sig,
// records every argv, fails a signtool run whose verb is in fail and, when script
// is not nil, fails every script with it.
type fake struct {
	store, sig string
	fail       []string
	script     error
	calls      [][]string
}

func (f *fake) run(_ context.Context, argv, _ []string) (string, error) {
	f.calls = append(f.calls, argv)
	if argv[0] != tool {
		if f.script != nil {
			return "", f.script
		}
		if strings.Contains(argv[len(argv)-1], "Get-AuthenticodeSignature") {
			return f.sig, nil
		}
		return f.store, nil
	}
	if slices.Contains(f.fail, argv[1]) {
		return "", errors.New("SignTool Error")
	}
	return "", nil
}

func opts(env string, f *fake) Options {
	return Options{Getenv: func(k string) string {
		if k == ThumbprintEnv {
			return env
		}
		return ""
	}, Tool: tool, Run: f.run, GOOS: "windows"}
}

var goodStore = strings.ToUpper(thumb) + "|True|1.3.6.1.5.5.7.3.3|CN=dsh test"

func TestBadInputsFailBeforeAnythingRuns(t *testing.T) {
	for name, env := range map[string]string{"unset": "", "short": "abc", "not hex": strings.Repeat("g", 40)} {
		f := &fake{store: goodStore}
		o := opts(env, f)
		_, perr := Preflight(t.Context(), o)
		serr := Sign(t.Context(), o, `C:\x\dsh.exe`)
		_, verr := Verify(t.Context(), o, `C:\x\dsh.exe`)
		for _, err := range []error{perr, serr, verr} {
			if err == nil || !strings.Contains(err.Error(), ThumbprintEnv) {
				t.Errorf("%s: error %v does not name %s", name, err, ThumbprintEnv)
			}
		}
		if len(f.calls) != 0 {
			t.Errorf("%s: ran %v before the inputs were valid", name, f.calls)
		}
	}
	f := &fake{store: goodStore}
	o := opts(thumb, f)
	o.GOOS = "linux"
	if _, err := Preflight(t.Context(), o); err == nil || len(f.calls) != 0 {
		t.Errorf("off Windows: err %v, calls %v", err, f.calls)
	}
}

func TestPreflightChecksTheCertificate(t *testing.T) {
	for store, want := range map[string]string{
		"missing": "no certificate",
		strings.ToUpper(thumb) + "|False|1.3.6.1.5.5.7.3.3|CN=dsh test": "no private key",
		strings.ToUpper(thumb) + "|True|1.3.6.1.5.5.7.3.1|CN=dsh test":  "not for code signing",
		"garbage": "unexpected",
	} {
		f := &fake{store: store}
		if _, err := Preflight(t.Context(), opts(thumb, f)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("store %q: err %v, want %q", store, err, want)
		}
		if err := Sign(t.Context(), opts(thumb, f), `C:\x\dsh.exe`); err == nil {
			t.Errorf("store %q: Sign signed", store)
		}
		for _, c := range f.calls {
			if c[0] == tool {
				t.Errorf("store %q: ran signtool %v", store, c)
			}
		}
	}
	c, err := Preflight(t.Context(), opts(thumb, &fake{store: goodStore}))
	if err != nil || c.Subject != "CN=dsh test" || c.Thumbprint != strings.ToUpper(thumb) {
		t.Fatalf("Preflight = %+v, %v", c, err)
	}
}

func TestSignIsUntimestamped(t *testing.T) {
	f := &fake{store: goodStore}
	if err := Sign(t.Context(), opts(thumb, f), `C:\x\dsh.exe`); err != nil {
		t.Fatal(err)
	}
	want := []string{tool, "sign", "/sha1", strings.ToUpper(thumb), "/fd", "sha256", `C:\x\dsh.exe`}
	if last := f.calls[len(f.calls)-1]; !slices.Equal(last, want) {
		t.Fatalf("sign argv %q, want %q", last, want)
	}
	for _, c := range f.calls {
		for _, a := range c {
			if strings.EqualFold(a, "/tr") || strings.EqualFold(a, "/t") || strings.EqualFold(a, "/td") {
				t.Errorf("argv %q timestamps", c)
			}
		}
	}
	f.fail = []string{"sign"}
	if err := Sign(t.Context(), opts(thumb, f), `C:\x\dsh.exe`); err == nil {
		t.Error("a failing signtool sign signed")
	}
}

func TestVerifyNeedsBothChecks(t *testing.T) {
	good := "Valid|" + strings.ToUpper(thumb) + "|CN=dsh test"
	f := &fake{sig: good}
	c, err := Verify(t.Context(), opts(thumb, f), `C:\x\dsh.exe`)
	if err != nil || c.Subject != "CN=dsh test" {
		t.Fatalf("Verify = %+v, %v", c, err)
	}
	if want := []string{tool, "verify", "/pa", `C:\x\dsh.exe`}; !slices.Equal(f.calls[0], want) {
		t.Errorf("verify argv %q, want %q", f.calls[0], want)
	}
	for sig, want := range map[string]string{
		"NotSigned||":                                    "not Valid",
		"HashMismatch|" + thumb + "|CN=x":                "not Valid",
		"Valid|" + strings.Repeat("A", 40) + "|CN=other": "not the " + ThumbprintEnv,
		"Valid": "unexpected",
	} {
		if _, err := Verify(t.Context(), opts(thumb, &fake{sig: sig}), `C:\x\dsh.exe`); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("signature %q: err %v, want %q", sig, err, want)
		}
	}
	f = &fake{sig: good, fail: []string{"verify"}}
	if _, err := Verify(t.Context(), opts(thumb, f), `C:\x\dsh.exe`); err == nil || !strings.Contains(err.Error(), "/pa") {
		t.Errorf("signtool verify refused, Verify = %v", err)
	}
	if len(f.calls) != 1 {
		t.Errorf("Get-AuthenticodeSignature ran after signtool refused: %v", f.calls)
	}
}

// A script that fails is an error of its own, never a missing certificate or an
// unsigned file, and nothing is signed after it.
func TestAScriptThatFailsIsReported(t *testing.T) {
	broken := errors.New("the Cert: drive cannot be read")
	f := &fake{store: goodStore, script: broken}
	if _, err := Preflight(t.Context(), opts(thumb, f)); !errors.Is(err, broken) || strings.Contains(err.Error(), "no certificate") {
		t.Errorf("Preflight = %v, want the script's error", err)
	}
	if err := Sign(t.Context(), opts(thumb, f), `C:\x\dsh.exe`); !errors.Is(err, broken) {
		t.Errorf("Sign = %v, want the script's error", err)
	}
	for _, c := range f.calls {
		if c[0] == tool {
			t.Errorf("ran signtool %v without a certificate", c)
		}
	}
	if _, err := Verify(t.Context(), opts(thumb, f), `C:\x\dsh.exe`); !errors.Is(err, broken) || strings.Contains(err.Error(), "not Valid") {
		t.Errorf("Verify = %v, want the script's error", err)
	}
}

// A test log may be kept as a record, so no error names a certificate's
// thumbprint, the configured one or another.
func TestNoErrorHoldsAThumbprint(t *testing.T) {
	const other = "FEDCBA9876543210FEDCBA9876543210FEDCBA98"
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	errs := map[string]error{}
	for name, store := range map[string]string{
		"store output before the answer": "warning " + goodStore,
		"another certificate's answer":   other + "|True|1.3.6.1.5.5.7.3.3|CN=other",
		"a short store answer":           other,
	} {
		_, errs[name] = Preflight(t.Context(), opts(thumb, &fake{store: store}))
	}
	for name, sig := range map[string]string{
		"signed by another certificate": "Valid|" + other + "|CN=other",
		"a short signature answer":      other,
	} {
		_, errs[name] = Verify(t.Context(), opts(thumb, &fake{sig: sig}), `C:\x\dsh.exe`)
	}
	_, errs["a program that prints one"] = Run(t.Context(), []string{exe}, []string{subprocesstest.RoleEnv + "=" + thumb})
	for name, err := range errs {
		if err == nil {
			t.Errorf("%s: no error", name)
		} else if s := strings.ToUpper(err.Error()); strings.Contains(s, strings.ToUpper(thumb)) || strings.Contains(s, other) {
			t.Errorf("%s: the error holds a thumbprint: %v", name, err)
		}
	}
}

func writeProgram(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("MZ"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// The zero Options read the thumbprint and signtool from the process: PATH before
// the SDK, and in the SDK the newest version for this architecture. Off Windows
// they are refused.
func TestZeroOptionsReadTheProcess(t *testing.T) {
	arch := map[string]string{"amd64": "x64", "arm64": "arm64", "386": "x86"}[runtime.GOARCH]
	sdk, bin := t.TempDir(), t.TempDir()
	t.Setenv(ThumbprintEnv, " "+thumb+" ")
	t.Setenv("PATH", bin)
	t.Setenv("ProgramFiles(x86)", sdk)
	if _, err := (Options{}).config(); runtime.GOOS != "windows" && (err == nil || !strings.Contains(err.Error(), "only on Windows, not "+runtime.GOOS)) {
		t.Fatalf("off Windows: %v", err)
	}
	o := Options{GOOS: "windows"}
	if _, err := o.config(); err == nil || !strings.Contains(err.Error(), "signtool.exe is neither on PATH") {
		t.Fatalf("without signtool: %v", err)
	}
	inSDK := func(version, arch string) string {
		return writeProgram(t, filepath.Join(sdk, "Windows Kits", "10", "bin", version, arch, "signtool.exe"))
	}
	inSDK("10.0.19041.0", arch)
	newest := inSDK("10.0.22621.0", arch)
	inSDK("10.0.26100.0", "other")
	c, err := o.config()
	if err != nil || c.tool != newest || c.thumb != strings.ToUpper(thumb) || c.run == nil {
		t.Fatalf("from the SDK: tool %q thumb %q, %v; want %q", c.tool, c.thumb, err, newest)
	}
	name := "signtool"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	onPath := writeProgram(t, filepath.Join(bin, name))
	if c, err = o.config(); err != nil || !strings.EqualFold(c.tool, onPath) {
		t.Fatalf("from PATH: tool %q, %v; want %q", c.tool, err, onPath)
	}
}

// Run answers with the program's standard output, turns a non-zero exit into an
// error holding what it printed, and hands on env but not the host's PSModulePath.
func TestRunReportsWhatTheProgramDid(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	role := func(r string) string { return subprocesstest.RoleEnv + "=" + r }
	out, err := Run(t.Context(), []string{exe, "/pa", `C:\x y\dsh.exe`}, []string{role(subprocesstest.RoleArgs)})
	if err != nil || strings.TrimSpace(out) != `["/pa","C:\\x y\\dsh.exe"]` {
		t.Errorf("the program's arguments = %q, %v", out, err)
	}
	out, err = Run(t.Context(), []string{exe, "3"}, []string{role(subprocesstest.RoleExit)})
	if err == nil || out != "" || !strings.Contains(err.Error(), filepath.Base(exe)+" exited 3") {
		t.Errorf("exit 3 = %q, %v", out, err)
	}
	out, err = Run(t.Context(), []string{exe}, []string{role("no such role")})
	if err == nil || out != "" || !strings.Contains(err.Error(), `unknown role "no such role"`) {
		t.Errorf("a failure on standard error = %q, %v", out, err)
	}
	if out, err := Run(t.Context(), []string{filepath.Join(t.TempDir(), "absent.exe")}, nil); err == nil {
		t.Errorf("a program that does not exist answered %q", out)
	}
	t.Setenv("PSModulePath", t.TempDir())
	out, err = Run(t.Context(), []string{exe}, []string{role(subprocesstest.RoleEnviron), psThumbEnv + "=" + thumb})
	if err != nil || !strings.Contains(out, psThumbEnv+"="+thumb) || strings.Contains(strings.ToUpper(out), "PSMODULEPATH=") {
		t.Errorf("the program's environment = %q, %v", out, err)
	}
}
