//go:build e2e

package e2e

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/release/pywheel"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/protoschema"
)

// pywOuterT is the suite's *testing.T; scenario temp folders hang off it.
var pywOuterT *testing.T

var (
	pywModuleRoot = filepath.Join("..", "..", "..")
	pywRepoRoot   = filepath.Join(pywModuleRoot, "..", "..")
	pywSourcesDir = filepath.Join(pywModuleRoot, "..", "sdk", "python", "dsh_sdk")
	pywSchemaPkg  = filepath.Join(pywModuleRoot, "internal", "wire", "protoschema")
)

type pywWorld struct {
	schema    protoschema.File
	generated []byte

	python  string
	binary  string
	version string
	target  pywheel.Target
	wheel   pywheel.Result
	scripts string
	exe     string
	runtime string

	wheels []pywheel.Result
}

func pywNormalize(b []byte) string { return strings.ReplaceAll(string(b), "\r\n", "\n") }

func pywTempDir() string { return pywOuterT.TempDir() }

// pywGoBuild builds pkg in dir for goos/goarch without cgo, stamping version.
func pywGoBuild(dir, pkg, goos, goarch, version string) (string, error) {
	out := filepath.Join(pywTempDir(), "dsh")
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
		return "", fmt.Errorf("go build %s for %s/%s: %v\n%s", pkg, goos, goarch, err, b)
	}
	return out, nil
}

func pywRun(name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = pywTempDir()
	cmd.Env = append(os.Environ(), "PYTHONDONTWRITEBYTECODE=1", "PIP_DISABLE_PIP_VERSION_CHECK=1", "DSH_BIN=")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("%s %v: %v\n%s", name, args, err, out)
	}
	return string(out), nil
}

var pywDefaultPreflightArgs = []string{"-m", "pip", "--version"}

func pywPreflight(python string, args ...string) error {
	if len(args) == 0 {
		args = pywDefaultPreflightArgs
	}
	if out, err := exec.Command(python, args...).CombinedOutput(); err != nil {
		return fmt.Errorf("preflight %s %s: %v\n%s (install CPython 3.10+ with pip or set DSH_PYTHON)", python, strings.Join(args, " "), err, out)
	}
	return nil
}

// --- Scenario: Generated Python stable ---

func (w *pywWorld) theCommittedProtocolSchema() error {
	data, err := os.ReadFile(filepath.Join(pywRepoRoot, filepath.FromSlash(protoschema.SchemaFile)))
	if err != nil {
		return err
	}
	f, err := protoschema.Load(data)
	if err != nil {
		return fmt.Errorf("load %s: %w", protoschema.SchemaFile, err)
	}
	if len(f.Methods) == 0 || len(f.Defs) == 0 || len(f.Errors) == 0 {
		return fmt.Errorf("schema has %d methods, %d defs, %d errors; want all non-empty", len(f.Methods), len(f.Defs), len(f.Errors))
	}
	w.schema = f
	return nil
}

func (w *pywWorld) thePythonGeneratorRuns() error {
	got, err := protoschema.Python(w.schema)
	if err != nil {
		return err
	}
	again, err := protoschema.Python(w.schema)
	if err != nil {
		return err
	}
	if string(got) != string(again) {
		return errors.New("two generator runs on the same schema differ")
	}
	w.generated = got
	return nil
}

func (w *pywWorld) theGeneratedModuleEqualsGolden(rel string) error {
	want, err := os.ReadFile(filepath.Join(pywSchemaPkg, filepath.FromSlash(rel)))
	if err != nil {
		return err
	}
	if pywNormalize(want) != pywNormalize(w.generated) {
		return fmt.Errorf("generated module differs from %s (run %s)", rel, protoschema.Regenerate)
	}
	return nil
}

func (w *pywWorld) theGeneratedModuleEqualsCommitted() error {
	want, err := os.ReadFile(filepath.Join(pywRepoRoot, filepath.FromSlash(protoschema.PythonFile)))
	if err != nil {
		return err
	}
	if pywNormalize(want) != pywNormalize(w.generated) {
		return fmt.Errorf("%s differs from the generator's output (run %s)", protoschema.PythonFile, protoschema.Regenerate)
	}
	return nil
}

func (w *pywWorld) everySchemaItemAppears() error {
	src := string(w.generated)
	var missing []string
	for _, m := range w.schema.Methods {
		want := strconv.Quote(m.Name)
		if m.Direction == "host-to-client" {
			want += ": HostMethod("
		}
		if !strings.Contains(src, want) {
			missing = append(missing, "method "+m.Name)
		}
	}
	for _, d := range w.schema.Defs {
		if !strings.Contains(src, "\nclass "+d.Name+"(_Message):\n") {
			missing = append(missing, "type "+d.Name)
		}
	}
	for _, e := range w.schema.Errors {
		if !strings.Contains(src, strconv.Quote(e.Reason)+": "+strconv.Itoa(e.Code)+",") {
			missing = append(missing, "error "+e.Reason)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("generated module lacks: %s", strings.Join(missing, ", "))
	}
	return nil
}

// --- Scenario: Wheel installs and runs on lane Python ---

func (w *pywWorld) theLanePythonPassesPreflight(command string) error {
	fields := strings.Fields(command)
	if len(fields) < 2 || fields[0] != "python" {
		return fmt.Errorf("preflight command %q must be \"python <args...>\"", command)
	}
	python := os.Getenv("DSH_PYTHON")
	if python == "" {
		python = "python"
		if _, err := exec.LookPath(python); err != nil {
			python = "python3"
		}
	}
	if err := pywPreflight(python, fields[1:]...); err != nil {
		return err
	}
	w.python = python
	return nil
}

func (w *pywWorld) aDshBinaryBuiltForThisHost(version string) error {
	tg, err := pywheel.Lookup(runtime.GOOS + "_" + runtime.GOARCH)
	if err != nil {
		return err
	}
	bin, err := pywGoBuild(pywModuleRoot, "./cmd/dsh", runtime.GOOS, runtime.GOARCH, version)
	if err != nil {
		return err
	}
	w.target, w.binary, w.version = tg, bin, version
	return nil
}

func (w *pywWorld) theWheelWriterBuildsTheWheel() error {
	res, err := pywheel.Write(pywheel.Options{Target: w.target, Version: w.version, Binary: w.binary, Sources: pywSourcesDir, OutDir: pywTempDir()})
	if err != nil {
		return err
	}
	pyv, err := pywheel.PythonVersion(w.version)
	if err != nil {
		return err
	}
	if got, want := filepath.Base(res.Path), pywheel.FileName(w.target, pyv); got != want {
		return fmt.Errorf("wheel file %s, want %s", got, want)
	}
	w.wheel = res
	return nil
}

func (w *pywWorld) theWheelIsInstalledIntoAVenv() error {
	venv := filepath.Join(pywTempDir(), "venv")
	if _, err := pywRun(w.python, "-m", "venv", venv); err != nil {
		return err
	}
	w.scripts, w.exe = filepath.Join(venv, "bin"), ""
	if runtime.GOOS == "windows" {
		w.scripts, w.exe = filepath.Join(venv, "Scripts"), ".exe"
	}
	_, err := pywRun(filepath.Join(w.scripts, "python"+w.exe), "-m", "pip", "install", "--no-index", "--no-deps", w.wheel.Path)
	return err
}

func (w *pywWorld) verifyRuntimeRuns() error {
	out, err := pywRun(filepath.Join(w.scripts, "python"+w.exe), "-c", "import dsh_sdk; rt = dsh_sdk.verify_runtime(); print(rt.version, rt.bundled)")
	if err != nil {
		return err
	}
	w.runtime = strings.TrimSpace(out)
	return nil
}

func (w *pywWorld) theBundledDshReportsVersion(version string) error {
	if want := version + " True"; w.runtime != want {
		return fmt.Errorf("verify_runtime() printed %q, want %q", w.runtime, want)
	}
	return nil
}

func (w *pywWorld) theConsoleCommandPrintsVersion(version string) error {
	out, err := pywRun(filepath.Join(w.scripts, "dsh"+w.exe), "--version")
	if err != nil {
		return err
	}
	if !strings.HasPrefix(out, "dsh "+version+" (") {
		return fmt.Errorf("dsh --version printed %q, want prefix %q", out, "dsh "+version+" (")
	}
	return nil
}

func (w *pywWorld) aMissingInterpreterFailsTheRow() error {
	missing := filepath.Join(pywTempDir(), "no-such-python"+w.exe)
	if err := pywPreflight(missing); err == nil {
		return fmt.Errorf("preflight against %s passed; a missing interpreter must fail the row", missing)
	}
	return nil
}

// --- Scenario: Wheel bytes deterministic ---

func (w *pywWorld) aLinuxBinaryAndVersion(version string) error {
	dir := pywTempDir()
	for name, body := range map[string]string{"go.mod": "module stub\n\ngo 1.22\n", "main.go": "package main\n\nfunc main() {}\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			return err
		}
	}
	bin, err := pywGoBuild(dir, ".", "linux", "amd64", "")
	if err != nil {
		return err
	}
	tg, err := pywheel.Lookup("linux_amd64")
	if err != nil {
		return err
	}
	w.target, w.binary, w.version = tg, bin, version
	return nil
}

func (w *pywWorld) theWheelWriterRunsTwice() error {
	for i := 0; i < 2; i++ {
		res, err := pywheel.Write(pywheel.Options{Target: w.target, Version: w.version, Binary: w.binary, Sources: pywSourcesDir, OutDir: pywTempDir()})
		if err != nil {
			return fmt.Errorf("run %d: %w", i+1, err)
		}
		w.wheels = append(w.wheels, res)
	}
	if w.wheels[0].Path == w.wheels[1].Path {
		return errors.New("both runs wrote the same path; want separate folders")
	}
	return nil
}

func (w *pywWorld) bothWheelsHaveTheSameSHA() error {
	if a, b := w.wheels[0].SHA256, w.wheels[1].SHA256; a == "" || a != b {
		return fmt.Errorf("wheel SHA-256 differ: %q vs %q", a, b)
	}
	return nil
}

func (w *pywWorld) theReportedSHAMatchesDisk() error {
	var sums []string
	for _, r := range w.wheels {
		b, err := os.ReadFile(r.Path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		got := hex.EncodeToString(sum[:])
		if got != r.SHA256 {
			return fmt.Errorf("%s: on-disk SHA-256 %s, reported %s", r.Path, got, r.SHA256)
		}
		sums = append(sums, got)
	}
	if sums[0] != sums[1] {
		return fmt.Errorf("on-disk SHA-256 differ: %s vs %s", sums[0], sums[1])
	}
	return nil
}

func (w *pywWorld) bothWheelsPassVerification() error {
	for _, r := range w.wheels {
		if err := pywheel.Verify(r.Path, w.target); err != nil {
			return err
		}
	}
	return nil
}

func InitializeScenario_connectors_plugins_credentials_and_operations_python_sdk_and_acceptance_wheel(ctx *godog.ScenarioContext) {
	w := &pywWorld{}

	ctx.Step(`^the committed protocol schema$`, w.theCommittedProtocolSchema)
	ctx.Step(`^the Python generator runs$`, w.thePythonGeneratorRuns)
	ctx.Step(`^the generated module equals "([^"]+)"$`, w.theGeneratedModuleEqualsGolden)
	ctx.Step(`^the generated module equals the committed Python client module$`, w.theGeneratedModuleEqualsCommitted)
	ctx.Step(`^every schema method, type and error code appears in the generated module$`, w.everySchemaItemAppears)

	ctx.Step(`^the lane Python passes the "([^"]+)" preflight$`, w.theLanePythonPassesPreflight)
	ctx.Step(`^a dsh binary built for this host with version "([^"]+)"$`, w.aDshBinaryBuiltForThisHost)
	ctx.Step(`^the wheel writer builds the wheel into a temporary folder$`, w.theWheelWriterBuildsTheWheel)
	ctx.Step(`^the wheel is installed with pip into a temporary venv$`, w.theWheelIsInstalledIntoAVenv)
	ctx.Step(`^verify_runtime\(\) runs in the venv$`, w.verifyRuntimeRuns)
	ctx.Step(`^the bundled dsh reports version "([^"]+)"$`, w.theBundledDshReportsVersion)
	ctx.Step(`^the venv's dsh console command prints version "([^"]+)"$`, w.theConsoleCommandPrintsVersion)
	ctx.Step(`^a preflight against a missing interpreter fails the row$`, w.aMissingInterpreterFailsTheRow)

	ctx.Step(`^a linux_amd64 dsh binary and version "([^"]+)"$`, w.aLinuxBinaryAndVersion)
	ctx.Step(`^the wheel writer runs twice into separate temporary folders$`, w.theWheelWriterRunsTwice)
	ctx.Step(`^both wheels have the same SHA-256$`, w.bothWheelsHaveTheSameSHA)
	ctx.Step(`^the reported SHA-256 matches the bytes on disk$`, w.theReportedSHAMatchesDisk)
	ctx.Step(`^both wheels pass the writer's own verification$`, w.bothWheelsPassVerification)
}

func TestE2E_connectors_plugins_credentials_and_operations_python_sdk_and_acceptance_wheel(t *testing.T) {
	pywOuterT = t
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_connectors_plugins_credentials_and_operations_python_sdk_and_acceptance_wheel,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"connectors_plugins_credentials_and_operations_python_sdk_and_acceptance_wheel.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("godog suite failed")
	}
}
