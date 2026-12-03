//go:build e2e

package e2e

// Stage 6.3 "Plugin Manifest Protocol and Grants" (DH-D-EXT-2/3, TC-20, INV-7).
//
// Every scenario drives the impl's real code: manifest.Inspect / Copy / Verify /
// SourceChanged over t.TempDir() trees (service:tempfs); the host-side protocol
// session (wire/plugin/proto) and its capability gate over the real stub plugin
// child built by testkit/stubplugin (service:stub-plugin); and the conformance
// kit's fixtures against the impl's committed goldens,
// internal/wire/plugin/kit/testdata/plugin/v1-*.golden (golden).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubplugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/version"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/manifest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/proto"
)

// pmgGoldenDir is the impl's committed protocol goldens, relative to this package.
var pmgGoldenDir = filepath.Join("..", "..", "..", "internal", "wire", "plugin", "kit", "testdata", "plugin")

var (
	pmgOuterT  *testing.T
	pmgStubBin string // built once per suite by stubplugin.Build
)

// ---------------------------------------------------------------------------
// Scenario-scoped testing.TB: stubplugin.Start registers cleanups and reports
// through Fatalf; this TB runs the cleanups when the scenario ends and turns
// every failure into the step's error instead of a Goexit on the suite goroutine.
// ---------------------------------------------------------------------------

type pmgFatal struct{}

type pmgTB struct {
	testing.TB

	mu       sync.Mutex
	cleanups []func()
	errs     []string
	ctx      context.Context
	cancel   context.CancelFunc
}

func newPMGTB() *pmgTB {
	ctx, cancel := context.WithCancel(context.Background())
	return &pmgTB{TB: pmgOuterT, ctx: ctx, cancel: cancel}
}

func (t *pmgTB) Helper()                   {}
func (t *pmgTB) Context() context.Context  { return t.ctx }
func (t *pmgTB) Cleanup(f func())          { t.mu.Lock(); t.cleanups = append(t.cleanups, f); t.mu.Unlock() }
func (t *pmgTB) Error(a ...any)            { t.record(fmt.Sprint(a...)) }
func (t *pmgTB) Errorf(f string, a ...any) { t.record(fmt.Sprintf(f, a...)) }
func (t *pmgTB) Fail()                     { t.record("failed") }
func (t *pmgTB) FailNow()                  { t.record("failed"); panic(pmgFatal{}) }
func (t *pmgTB) Fatal(a ...any)            { t.record(fmt.Sprint(a...)); panic(pmgFatal{}) }
func (t *pmgTB) Fatalf(f string, a ...any) { t.record(fmt.Sprintf(f, a...)); panic(pmgFatal{}) }
func (t *pmgTB) Skip(a ...any) {
	t.Fatal(append([]any{"skip is not allowed in a required scenario: "}, a...)...)
}
func (t *pmgTB) Skipf(f string, a ...any) {
	t.Fatalf("skip is not allowed in a required scenario: "+f, a...)
}
func (t *pmgTB) SkipNow()                { t.Fatal("skip is not allowed in a required scenario") }
func (t *pmgTB) Skipped() bool           { return false }
func (t *pmgTB) Failed() bool            { t.mu.Lock(); defer t.mu.Unlock(); return len(t.errs) > 0 }
func (t *pmgTB) record(msg string)       { t.mu.Lock(); t.errs = append(t.errs, msg); t.mu.Unlock() }
func (t *pmgTB) Logf(f string, a ...any) { pmgOuterT.Logf(f, a...) }
func (t *pmgTB) Log(a ...any)            { pmgOuterT.Log(a...) }
func (t *pmgTB) Setenv(string, string)   { t.Fatal("pmgTB: Setenv is not supported") }
func (t *pmgTB) Chdir(string)            { t.Fatal("pmgTB: Chdir is not supported") }
func (t *pmgTB) Name() string            { return pmgOuterT.Name() }
func (t *pmgTB) TempDir() string {
	dir, err := os.MkdirTemp("", "pmg-e2e-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func (t *pmgTB) err() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.errs) == 0 {
		return nil
	}
	return errors.New(strings.Join(t.errs, "; "))
}

func (t *pmgTB) close() error {
	t.cancel()
	t.mu.Lock()
	cs := t.cleanups
	t.cleanups = nil
	t.mu.Unlock()
	for i := len(cs) - 1; i >= 0; i-- {
		func() {
			defer func() {
				if r := recover(); r != nil {
					if _, ok := r.(pmgFatal); !ok {
						t.record(fmt.Sprint("cleanup panic: ", r))
					}
				}
			}()
			cs[i]()
		}()
	}
	return t.err()
}

// run executes f, turning a Fatal (pmgFatal panic) or any recorded error into
// the step's error.
func (t *pmgTB) run(f func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(pmgFatal); !ok {
				panic(r)
			}
			err = t.err()
		}
	}()
	if err := f(); err != nil {
		return err
	}
	return t.err()
}

// ---------------------------------------------------------------------------
// Scenario state
// ---------------------------------------------------------------------------

type pmgWorld struct {
	tb *pmgTB

	// approved copy
	src, home, copyDir, recorded string
	report                       manifest.Report

	// stub plugin
	grants  []plugin.Capability
	session *proto.Session
	logs    *testkit.Buffer
	method  string
	out     string // host log once the stub reported its outcome

	// conformance kit
	fixtures []kit.Fixture
	encoded  map[string][]byte
	trip     map[string][]byte
	goldens  map[string][]byte
}

func (w *pmgWorld) startSession(p *stubplugin.Process, m *plugin.Manifest, grants []plugin.Capability) {
	w.logs = &testkit.Buffer{}
	s, err := proto.Start(context.Background(), p.Stdout, p.Stdin, proto.Config{
		Manifest: m, Grants: grants, StartupTimeout: 30 * time.Second,
		Log: slog.New(slog.NewTextHandler(w.logs, nil)),
	})
	if err != nil {
		w.tb.Fatalf("proto.Start: %v\nstub stderr: %s", err, p.Stderr.String())
	}
	w.tb.Cleanup(s.Close)
	w.session = s
}

// ---- Scenario: Changed source does not change the approved copy ----------

func (w *pmgWorld) aPluginDirectory(name, text string) error {
	return w.tb.run(func() error {
		exe := "stub-plugin"
		if runtime.GOOS == "windows" {
			exe += ".exe"
		}
		bin, err := os.ReadFile(pmgStubBin)
		if err != nil {
			return err
		}
		mf, err := json.Marshal(map[string]any{
			"manifest": 1, "name": name, "version": "1.0.0", "title": "Hello", "protocol": plugin.ProtocolPlugin,
			"protocolVersions": []int{1},
			"run":              map[string]any{"command": "./" + exe, "args": []string{"-name", name, "-version", "1.0.0", "-text-file", "greeting.txt"}},
			"requires":         map[string]string{"dsh": ">=0.4.0"},
			"capabilities":     []map[string]string{{"name": plugin.CapToolsOffer, "reason": "offers greet"}},
		})
		if err != nil {
			return err
		}
		w.src = w.tb.TempDir()
		for file, body := range map[string][]byte{exe: bin, "greeting.txt": []byte(text), plugin.ManifestFile: mf} {
			if err := os.WriteFile(filepath.Join(w.src, file), body, 0o755); err != nil {
				return err
			}
		}
		return nil
	})
}

func (w *pmgWorld) inspectedAndApproved() error {
	return w.tb.run(func() error {
		w.report = manifest.Inspect(w.src, manifest.Host{OS: runtime.GOOS, DSH: version.MustParse("0.4.2")})
		if !w.report.OK() {
			return fmt.Errorf("inspect refused the plugin directory: %v", w.report.Err())
		}
		w.recorded = w.report.Digest
		if w.recorded == "" {
			return errors.New("inspect recorded no digest")
		}
		w.home = w.tb.TempDir()
		dir, err := manifest.Copy(w.src, filepath.Join(w.home, "plugins", string(w.report.Manifest.Name), "code"), w.recorded)
		if err != nil {
			return fmt.Errorf("approve copy: %w", err)
		}
		if !strings.HasPrefix(dir, w.home) {
			return fmt.Errorf("the approved copy %s is outside the temp home %s", dir, w.home)
		}
		w.copyDir = dir
		return nil
	})
}

func (w *pmgWorld) sourceModified(file, text string) error {
	return os.WriteFile(filepath.Join(w.src, file), []byte(text), 0o644)
}

func (w *pmgWorld) sourceReportedChanged() error {
	if !manifest.SourceChanged(w.src, w.recorded) {
		return errors.New("the modified source was not reported changed")
	}
	return nil
}

func (w *pmgWorld) copyVerifies() error {
	if err := manifest.Verify(w.copyDir, w.recorded); err != nil {
		return fmt.Errorf("the approved copy does not verify: %w", err)
	}
	return nil
}

func (w *pmgWorld) copyDigestEqualsRecorded() error {
	got, err := manifest.Digest(w.copyDir)
	if err != nil {
		return err
	}
	if got != w.recorded {
		return fmt.Errorf("approved copy digest %s, recorded %s", got, w.recorded)
	}
	src, err := manifest.Digest(w.src)
	if err != nil {
		return err
	}
	if src == w.recorded {
		return errors.New("the modified source still has the recorded digest")
	}
	return nil
}

func (w *pmgWorld) greetFromCopy(want string) error {
	return w.tb.run(func() error {
		run := w.report.Manifest.Run
		argv := append([]string{filepath.Join(w.copyDir, filepath.FromSlash(run.Command))}, run.Args...)
		p := stubplugin.Start(w.tb, argv, w.copyDir)
		w.startSession(p, w.report.Manifest, []plugin.Capability{{Name: plugin.CapToolsOffer}})
		tools := w.session.Tools()
		if len(tools) != 1 || tools[0].Name != "greet" {
			return fmt.Errorf("tools %+v, want greet", tools)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		var res proto.CallResult
		if err := w.session.Call(ctx, plugin.MethodToolsCall, proto.ToolsCallParams{CallID: "c1", Name: "greet", Arguments: json.RawMessage(`{}`)}, &res); err != nil {
			return fmt.Errorf("tools/call greet: %w", err)
		}
		if len(res.Content) != 1 || res.Content[0].Text != want {
			return fmt.Errorf("greet = %+v, want %q", res, want)
		}
		return nil
	})
}

// ---- Scenario: Ungranted capability refused --------------------------------

func (w *pmgWorld) stubGrantedOnly(name, capability string) error {
	if _, ok := plugin.LookupCapability(capability); !ok {
		return fmt.Errorf("%s is not a capability", capability)
	}
	w.grants = []plugin.Capability{{Name: capability}}
	w.src = name
	return nil
}

func (w *pmgWorld) itRequests(method, params string) error {
	return w.tb.run(func() error {
		w.method = method
		o := stubplugin.Options{Name: w.src, Version: "1.0.0", Request: method, Params: params}
		p := stubplugin.Start(w.tb, append([]string{pmgStubBin}, o.Flags()...), w.tb.TempDir())
		w.startSession(p, &plugin.Manifest{Name: plugin.ID(w.src), Version: "1.0.0"}, w.grants)
		want := "stub-plugin: " + method + " ->"
		deadline := time.Now().Add(30 * time.Second)
		for !strings.Contains(w.logs.String(), want) {
			if time.Now().After(deadline) {
				return fmt.Errorf("the stub never reported its outcome %q:\n%s\nstub stderr: %s", want, w.logs.String(), p.Stderr.String())
			}
			time.Sleep(10 * time.Millisecond)
		}
		w.out = w.logs.String()
		return nil
	})
}

func (w *pmgWorld) hostRefuses(reason, why string) error {
	want := "stub-plugin: " + w.method + " -> " + reason
	// Only the stub's own outcome line proves what was answered on the wire;
	// the host's WARN refusal line carries the deny reason too.
	answer := ""
	for _, line := range strings.Split(w.out, "\n") {
		if i := strings.Index(line, want); i >= 0 {
			answer = line[i:]
			break
		}
	}
	if answer == "" {
		return fmt.Errorf("the plugin was not answered %q:\n%s", want, w.out)
	}
	row, ok := plugin.LookupMethod(w.method)
	if !ok {
		return fmt.Errorf("method %q is not in the method table", w.method)
	}
	if row.Needs == "" {
		return fmt.Errorf("method %q needs no capability, so it cannot be refused as not granted", w.method)
	}
	for _, s := range []string{why, row.Needs} {
		if !strings.Contains(answer, s) {
			return fmt.Errorf("the answer the plugin received lacks %q: %s", s, answer)
		}
	}
	if slices.ContainsFunc(w.grants, func(c plugin.Capability) bool { return c.Name == row.Needs }) {
		return fmt.Errorf("%s is granted", row.Needs)
	}
	return nil
}

func (w *pmgWorld) hostLogsRefusal(method string) error {
	for _, s := range []string{"level=WARN", "plugin message refused", "method=" + method, "reason=" + plugin.ReasonCapabilityDenied, plugin.DenyNotGranted} {
		if !strings.Contains(w.out, s) {
			return fmt.Errorf("the host log lacks %q:\n%s", s, w.out)
		}
	}
	return nil
}

func (w *pmgWorld) denialsCount(n int) error {
	if got := w.session.Denials(); got != int64(n) {
		return fmt.Errorf("denials = %d, want %d", got, n)
	}
	return nil
}

// ---- Scenario: Conformance kit round trip ----------------------------------

func (w *pmgWorld) theFixtures() error {
	w.fixtures = kit.Fixtures()
	if len(w.fixtures) == 0 {
		return errors.New("the kit has no fixtures")
	}
	w.goldens = map[string][]byte{}
	for _, f := range w.fixtures {
		b, err := os.ReadFile(filepath.Join(pmgGoldenDir, "v1-"+f.Name+".golden"))
		if err != nil {
			return fmt.Errorf("committed golden for %s: %w", f.Name, err)
		}
		w.goldens[f.Name] = b
	}
	return nil
}

func (w *pmgWorld) kitEncodesAndDecodes() error {
	w.encoded, w.trip = map[string][]byte{}, map[string][]byte{}
	for _, f := range w.fixtures {
		if _, dup := w.encoded[f.Name]; dup {
			return fmt.Errorf("fixture %s twice", f.Name)
		}
		line, err := kit.Encode(f)
		if err != nil {
			return fmt.Errorf("encode %s: %w", f.Name, err)
		}
		w.encoded[f.Name] = append(line, '\n')
		got, err := kit.RoundTrip(f.Method, bytes.TrimSuffix(w.goldens[f.Name], []byte("\n")))
		if err != nil {
			return fmt.Errorf("round trip %s: %w", f.Name, err)
		}
		w.trip[f.Name] = got
	}
	return nil
}

func (w *pmgWorld) encodingsEqualGoldens(string) error {
	for _, f := range w.fixtures {
		if !bytes.Equal(w.encoded[f.Name], w.goldens[f.Name]) {
			return fmt.Errorf("v1-%s: encoded\n%s\ngolden\n%s", f.Name, w.encoded[f.Name], w.goldens[f.Name])
		}
	}
	return nil
}

func (w *pmgWorld) goldensRoundTrip() error {
	for _, f := range w.fixtures {
		want := bytes.TrimSuffix(w.goldens[f.Name], []byte("\n"))
		if !bytes.Equal(w.trip[f.Name], want) {
			return fmt.Errorf("v1-%s: round trip changed the bytes:\n got %s\nwant %s", f.Name, w.trip[f.Name], want)
		}
	}
	return nil
}

func (w *pmgWorld) everyGoldenHasFixture() error {
	files, err := filepath.Glob(filepath.Join(pmgGoldenDir, "v1-*.golden"))
	if err != nil {
		return err
	}
	var orphans []string
	for _, f := range files {
		name := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(f), "v1-"), ".golden")
		if name == "schema" {
			continue // the JSON Schema golden, not a message
		}
		if !slices.ContainsFunc(w.fixtures, func(x kit.Fixture) bool { return x.Name == name }) {
			orphans = append(orphans, name)
		}
	}
	if len(orphans) > 0 {
		return fmt.Errorf("goldens with no fixture: %v", orphans)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Registration
// ---------------------------------------------------------------------------

func InitializeScenario_connectors_plugins_credentials_and_operations_plugin_manifest_protocol_and_grants(ctx *godog.ScenarioContext) {
	w := &pmgWorld{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*w = pmgWorld{tb: newPMGTB()}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if cerr := w.tb.close(); cerr != nil && err == nil {
			return c, cerr
		}
		return c, nil
	})

	ctx.Step(`^a plugin directory "([^"]*)" whose greet tool answers "([^"]*)"$`, w.aPluginDirectory)
	ctx.Step(`^the directory is inspected and approved into a temp home$`, w.inspectedAndApproved)
	ctx.Step(`^the source file "([^"]*)" is modified to "([^"]*)"$`, w.sourceModified)
	ctx.Step(`^the source is reported changed against the recorded digest$`, w.sourceReportedChanged)
	ctx.Step(`^the approved copy verifies against the recorded digest$`, w.copyVerifies)
	ctx.Step(`^the approved copy's digest equals the recorded one$`, w.copyDigestEqualsRecorded)
	ctx.Step(`^the plugin started from the approved copy answers greet with "([^"]*)"$`, w.greetFromCopy)

	ctx.Step(`^the stub plugin "([^"]*)" granted "([^"]*)" only$`, w.stubGrantedOnly)
	ctx.Step(`^it requests "([^"]*)" with params '([^']*)'$`, w.itRequests)
	ctx.Step(`^the host refuses with "([^"]*)" because "([^"]*)"$`, w.hostRefuses)
	ctx.Step(`^the host logs the refusal of "([^"]*)"$`, w.hostLogsRefusal)
	ctx.Step(`^the session counts (\d+) denials?$`, w.denialsCount)

	ctx.Step(`^the protocol v1 message fixtures$`, w.theFixtures)
	ctx.Step(`^the kit encodes and decodes them$`, w.kitEncodesAndDecodes)
	ctx.Step(`^every encoding equals its committed "([^"]*)"$`, w.encodingsEqualGoldens)
	ctx.Step(`^every golden decodes strictly and re-encodes to the same bytes$`, w.goldensRoundTrip)
	ctx.Step(`^every committed message golden has a fixture$`, w.everyGoldenHasFixture)
}

func TestE2E_connectors_plugins_credentials_and_operations_plugin_manifest_protocol_and_grants(t *testing.T) {
	pmgOuterT = t
	pmgStubBin = stubplugin.Build(t)
	suite := godog.TestSuite{
		Name:                "connectors_plugins_credentials_and_operations_plugin_manifest_protocol_and_grants",
		ScenarioInitializer: InitializeScenario_connectors_plugins_credentials_and_operations_plugin_manifest_protocol_and_grants,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"connectors_plugins_credentials_and_operations_plugin_manifest_protocol_and_grants.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("godog suite failed")
	}
}
