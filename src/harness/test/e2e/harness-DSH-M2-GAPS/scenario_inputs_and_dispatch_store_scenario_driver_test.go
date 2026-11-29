//go:build e2e

// Stage store-scenario-driver (harness:DSH-M2-GAPS gap G2): the guarded DH-S-16
// inputs file and the test-only dsh-scenario-driver. The driver package carries
// //go:build testhook && e2e, so this suite (-tags e2e) builds it as a program and
// checks the store it writes through the session store's own API. The tools
// module's inputs.Load and guarded.Inputs run in a probe compiled into that module
// with a go build -overlay (the probe's source lives in a temp dir; nothing is
// written to the tree), and its encoding round trip runs as its own go test.
package e2e

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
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

	"github.com/cucumber/godog"
	// The SQLite driver, registered as "sqlite", for the read-only inspection of
	// an interrupted deletion that sqlite.OpenHome would finish (test-only).
	_ "modernc.org/sqlite"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/spill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

const (
	ssdDriverPkg  = "./internal/testkit/scenariodriver/cmd/dsh-scenario-driver"
	ssdStandinPkg = "./internal/testkit/claudestandin/cmd/claude-standin"
	ssdProbeDir   = "zz_ssd_e2eprobe"
	ssdStep       = 60 * time.Second
	ssdReady      = 30 * time.Second
	// ssdLargeEvents is scenariodriver.LargeEvents (the package is testhook-only).
	ssdLargeEvents = 10_000
)

// ssdT is the suite's test: temp dirs, builds and launched trees hang off it.
var ssdT *testing.T

// ssdTB hands the suite's test to the test kits; a kit fatal becomes a panic that
// ssdTry returns as the step's error, so no kit calls FailNow from a step.
type ssdTB struct{ testing.TB }

type ssdFatal struct{ msg string }

func (t ssdTB) Fatal(args ...any)                 { panic(ssdFatal{fmt.Sprint(args...)}) }
func (t ssdTB) Fatalf(format string, args ...any) { panic(ssdFatal{fmt.Sprintf(format, args...)}) }
func (t ssdTB) FailNow()                          { panic(ssdFatal{"FailNow"}) }
func (t ssdTB) Helper()                           {}

func ssdTry(f func(tb testing.TB)) (err error) {
	defer func() {
		if r := recover(); r != nil {
			fe, ok := r.(ssdFatal)
			if !ok {
				panic(r)
			}
			err = errors.New(fe.msg)
		}
	}()
	f(ssdTB{ssdT})
	return nil
}

// Programs built once per suite.
var (
	ssdBuildOnce sync.Once
	ssdDsh       string
	ssdDriver    string
	ssdBuildErr  error

	ssdStandinOnce sync.Once
	ssdStandin     string
	ssdStandinErr  error

	ssdProbeOnce sync.Once
	ssdProbe     string
	ssdProbeErr  error
)

func ssdModule() (mod, gate string, err error) {
	mod, err = dshbin.ModuleDir()
	if err != nil {
		return "", "", err
	}
	return mod, filepath.Join(mod, "..", "..", "tools", "harness-gate"), nil
}

func ssdExe(p string) string {
	if runtime.GOOS == "windows" {
		return p + ".exe"
	}
	return p
}

// ssdGo runs the go tool in dir; gate runs set GOWORK=off as the tools module requires.
func ssdGo(dir string, gate bool, args ...string) (string, int, error) {
	gobin, err := exec.LookPath("go")
	if err != nil {
		return "", -1, fmt.Errorf("the go tool is required: %w", err)
	}
	cmd := exec.Command(gobin, args...)
	cmd.Dir = dir
	cmd.Env = os.Environ()
	if gate {
		cmd.Env = append(cmd.Env, "GOWORK=off")
	}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err = cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return out.String(), ee.ExitCode(), nil
	}
	if err != nil {
		return out.String(), -1, err
	}
	return out.String(), 0, nil
}

// ssdProbeSrc is the probe's main package, overlaid into the tools module.
const ssdProbeSrc = `package main

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/guarded"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/inputs"
)

type entry struct {
	Name, Value string
	Line        int
}

type result struct {
	Entries []entry
	Names   []string
	HasFile bool
	Error   string
}

func main() {
	var r result
	switch os.Args[1] {
	case "load":
		f, err := inputs.Load(os.Args[2])
		if err != nil {
			r.Error = err.Error()
		}
		r.HasFile = f.Path != "" || f.Entries != nil
		for _, e := range f.Entries {
			r.Entries = append(r.Entries, entry{e.Name, e.Value, e.Line})
		}
	case "derive":
		src, err := os.ReadFile(os.Args[2])
		if err == nil {
			r.Names, err = guarded.Inputs(filepath.Base(os.Args[2]), src, os.Args[3])
		}
		if err != nil {
			r.Error = err.Error()
		}
	}
	_ = json.NewEncoder(os.Stdout).Encode(r)
}
`

type ssdProbeEntry struct {
	Name, Value string
	Line        int
}

type ssdProbeResult struct {
	Entries []ssdProbeEntry
	Names   []string
	HasFile bool
	Error   string
}

func ssdBuildProbe() (string, error) {
	ssdProbeOnce.Do(func() {
		_, gate, err := ssdModule()
		if err != nil {
			ssdProbeErr = err
			return
		}
		dir := ssdT.TempDir()
		src := filepath.Join(dir, "main.go")
		if err := os.WriteFile(src, []byte(ssdProbeSrc), 0o600); err != nil {
			ssdProbeErr = err
			return
		}
		target, err := filepath.Abs(filepath.Join(gate, ssdProbeDir, "main.go"))
		if err != nil {
			ssdProbeErr = err
			return
		}
		ov, _ := json.Marshal(map[string]map[string]string{"Replace": {target: src}})
		ovPath := filepath.Join(dir, "overlay.json")
		if err := os.WriteFile(ovPath, ov, 0o600); err != nil {
			ssdProbeErr = err
			return
		}
		out := ssdExe(filepath.Join(dir, "probe"))
		text, code, err := ssdGo(gate, true, "build", "-overlay", ovPath, "-o", out, "./"+ssdProbeDir)
		if err != nil || code != 0 {
			ssdProbeErr = fmt.Errorf("building the inputs probe in tools/harness-gate: %v exit %d\n%s", err, code, text)
			return
		}
		if _, err := os.Stat(filepath.Join(gate, ssdProbeDir)); !errors.Is(err, fs.ErrNotExist) {
			ssdProbeErr = fmt.Errorf("the overlay probe left %s in the tree", ssdProbeDir)
			return
		}
		ssdProbe = out
	})
	return ssdProbe, ssdProbeErr
}

func ssdRunProbe(args ...string) (ssdProbeResult, error) {
	var r ssdProbeResult
	p, err := ssdBuildProbe()
	if err != nil {
		return r, err
	}
	out, err := exec.Command(p, args...).Output()
	if err != nil {
		return r, fmt.Errorf("probe %v: %v", args, err)
	}
	if err := json.Unmarshal(out, &r); err != nil {
		return r, fmt.Errorf("probe %v printed %q: %v", args, out, err)
	}
	return r, nil
}

func ssdBuildPrograms() error {
	ssdBuildOnce.Do(func() {
		mod, _, err := ssdModule()
		if err != nil {
			ssdBuildErr = err
			return
		}
		ssdBuildErr = ssdTry(func(tb testing.TB) {
			ssdDsh = launcher.Build(tb, mod, dshbin.DshPackage, "testhook")
			ssdDriver = launcher.Build(tb, mod, ssdDriverPkg, "testhook", "e2e")
		})
		if ssdBuildErr == nil {
			ssdBuildErr = dshbin.Verify(ssdDsh, []string{"testhook"})
		}
		if ssdBuildErr == nil {
			ssdBuildErr = dshbin.Verify(ssdDriver, []string{"testhook", "e2e"})
		}
	})
	return ssdBuildErr
}

// ssdState is the driver's {home}.driver/{proc}.json.
type ssdState struct {
	Proc      string `json:"proc"`
	DriverPid int    `json:"driverPid"`
	DshPid    int    `json:"dshPid"`
	Addr      string `json:"addr"`
	Token     string `json:"token"`
	Home      string `json:"home"`
}

func ssdStatePath(root, proc string) string {
	return filepath.Join(filepath.Clean(root)+".driver", proc+".json")
}

func ssdReadState(root, proc string) (ssdState, error) {
	var st ssdState
	data, err := os.ReadFile(ssdStatePath(root, proc))
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(data, &st); err != nil {
		return st, err
	}
	if st.DshPid == 0 || st.Token == "" {
		return st, errors.New("state not complete")
	}
	return st, nil
}

var (
	ssdSessionRE = regexp.MustCompile(`(?m)^session=(\S+)\s*$`)
	ssdPlaceRE   = regexp.MustCompile(`\{[a-z]+\}`)
)

// ssdWorld is one scenario's state.
type ssdWorld struct {
	mod, gate string

	// inputs
	envPath  string
	sources  map[string][2]string // scenario -> file, test
	derived  map[string][]string
	entries  []ssdProbeEntry
	cases    []ssdCase
	loaded   map[string]ssdProbeResult
	rtOut    string
	rtCode   int
	rtEvents map[string]string // test -> final action
	rtOutput map[string]string // test -> output

	// driver
	root    string
	served  []ssdServe
	state   ssdState
	session string
	seeded  string
	large   string
	worker  int
	// largeUID and largeLeft are the tombstoned session's row key and the event
	// rows the killed worker left; deleteOut is the following delete's output.
	largeUID  int64
	largeLeft int64
	deleteOut string
	lastOut   string

	// templates
	stub     string
	tm       map[string]string
	ran      map[string]bool
	done     map[string]ssdRun
	ws       string
	record   string
	listDeps string
}

// ssdRun is what one template run left behind: the file its bare argv[0]
// resolved to through the PATH it ran with, and the documented line it printed
// (empty for serve templates, whose readiness spawn already awaited).
type ssdRun struct {
	resolved, line string
	served         bool
}

type ssdCase struct {
	name, content, reason string
	line                  int
	path                  string
}

type ssdServe struct {
	root, proc string
	host       *launcher.Host
	env        []string
}

func newSsdWorld() *ssdWorld {
	return &ssdWorld{derived: map[string][]string{}, loaded: map[string]ssdProbeResult{}, ran: map[string]bool{}, done: map[string]ssdRun{}}
}

func (w *ssdWorld) init() error {
	if w.mod != "" {
		return nil
	}
	var err error
	w.mod, w.gate, err = ssdModule()
	return err
}

// --- every STORE and FS-3 input has a driver template ----------------------

func (w *ssdWorld) theScenarioSources(env string) error {
	if err := w.init(); err != nil {
		return err
	}
	dir := filepath.Join(w.mod, "internal", "testkit", "scenarios")
	w.sources = map[string][2]string{
		"DH-E-STORE-1": {filepath.Join(dir, "store_two_process_scenario_test.go"), "TestTwoProcessesShareOneHomeWithOneWriter"},
		"DH-E-STORE-2": {filepath.Join(dir, "store_crash_recovery_scenario_test.go"), "TestKilledHostRecoversHonestly"},
		"DH-E-STORE-6": {filepath.Join(dir, "store_deletion_scenario_test.go"), "TestDeletedSessionLeavesNothingBehind"},
		"DH-E-FS-3":    {filepath.Join(dir, "fs_two_process_scenario_test.go"), "TestTwoProcessesAndAnEditorChangeOneFile"},
	}
	for id, s := range w.sources {
		if _, err := os.Stat(s[0]); err != nil {
			return fmt.Errorf("the scenario source of %s: %v", id, err)
		}
	}
	w.envPath = filepath.Join(w.gate, "inputs", env)
	_, err := os.Stat(w.envPath)
	return err
}

func (w *ssdWorld) deriveAndLoad() error {
	for id, s := range w.sources {
		r, err := ssdRunProbe("derive", s[0], s[1])
		if err != nil {
			return err
		}
		if r.Error != "" {
			return fmt.Errorf("guarded.Inputs of %s: %s", id, r.Error)
		}
		w.derived[id] = r.Names
	}
	r, err := ssdRunProbe("load", w.envPath)
	if err != nil {
		return err
	}
	if r.Error != "" {
		return fmt.Errorf("inputs.Load: %s", r.Error)
	}
	w.entries = r.Entries
	return nil
}

func (w *ssdWorld) storeNames() []string {
	var out []string
	for _, id := range []string{"DH-E-STORE-1", "DH-E-STORE-2", "DH-E-STORE-6"} {
		for _, n := range w.derived[id] {
			if strings.HasPrefix(n, "DSH_SCENARIO_STORE") && !slices.Contains(out, n) {
				out = append(out, n)
			}
		}
	}
	slices.Sort(out)
	return out
}

// ssdG6 are DH-E-FS-3's profile settings, committed by the G6 filesystem-profile
// workstream (operator decision g2-fs3-input-shape), not by this stage.
var ssdG6 = []string{"DSH_SCENARIO_FS3_LAYER", "DSH_SCENARIO_FS3_LOCK_TIMEOUT", "DSH_SCENARIO_FS3_MODEL", "DSH_SCENARIO_FS3_ROUTE"}

func (w *ssdWorld) derivesTwentyStoreNamesAndTheEditor() error {
	names := w.storeNames()
	if len(names) != 20 {
		return fmt.Errorf("guarded.Inputs derived %d STORE names, want 20: %q", len(names), names)
	}
	for prefix, want := range map[string]int{"DSH_SCENARIO_STORE1_": 6, "DSH_SCENARIO_STORE2_": 6, "DSH_SCENARIO_STORE6_": 8} {
		n := 0
		for _, x := range names {
			if strings.HasPrefix(x, prefix) {
				n++
			}
		}
		if n != want {
			return fmt.Errorf("%d %s* names derived, want %d: %q", n, prefix, want, names)
		}
	}
	if !slices.Contains(w.derived["DH-E-FS-3"], "DSH_SCENARIO_FS3_EDITOR") {
		return fmt.Errorf("guarded.Inputs of DH-E-FS-3 does not derive DSH_SCENARIO_FS3_EDITOR: %q", w.derived["DH-E-FS-3"])
	}
	return nil
}

func (w *ssdWorld) count() map[string]int {
	c := map[string]int{}
	for _, e := range w.entries {
		c[e.Name]++
	}
	return c
}

func (w *ssdWorld) everyDerivedNameHasOneEntry() error {
	c := w.count()
	for _, n := range append(w.storeNames(), "DSH_SCENARIO_FS3_EDITOR") {
		if c[n] != 1 {
			return fmt.Errorf("%s has %d entries in %s, want exactly 1", n, c[n], filepath.Base(w.envPath))
		}
	}
	return nil
}

func (w *ssdWorld) g6SettingsHaveNoEntry() error {
	c := w.count()
	for _, n := range w.derived["DH-E-FS-3"] {
		if n == "DSH_SCENARIO_FS3_EDITOR" {
			continue
		}
		if !slices.Contains(ssdG6, n) {
			return fmt.Errorf("guarded.Inputs derives %s for DH-E-FS-3, which neither this stage nor G6 owns", n)
		}
		if c[n] != 0 {
			return fmt.Errorf("%s is in the file; the G6 filesystem-profile workstream commits it", n)
		}
	}
	return nil
}

func (w *ssdWorld) noEntryIsUnneeded() error {
	need := append(w.storeNames(), "DSH_SCENARIO_FS3_EDITOR")
	for _, e := range w.entries {
		if !slices.Contains(need, e.Name) {
			return fmt.Errorf("%s (line %d) is no input STORE-1, -2, -6 or FS-3 reads", e.Name, e.Line)
		}
	}
	if len(w.entries) != len(need) {
		return fmt.Errorf("%d entries, want %d", len(w.entries), len(need))
	}
	return nil
}

func (w *ssdWorld) storeValuesRunTheDriver(first string) error {
	for _, e := range w.entries {
		if !strings.HasPrefix(e.Name, "DSH_SCENARIO_STORE") {
			continue
		}
		if f, _, _ := strings.Cut(e.Value, " "); f != first {
			return fmt.Errorf("%s runs %q, want %s", e.Name, f, first)
		}
		for _, bad := range []string{"/tmp", "/home/", "/Users/", `:\`, "%TEMP%", "$TMPDIR", "$HOME"} {
			if strings.Contains(e.Value, bad) {
				return fmt.Errorf("%s names a machine path (%s): %s", e.Name, bad, e.Value)
			}
		}
	}
	return nil
}

func (w *ssdWorld) theEditorIsTheCommittedScript(name, runs string) error {
	var v string
	for _, e := range w.entries {
		if e.Name == "DSH_SCENARIO_FS3_EDITOR" {
			v = e.Value
		}
	}
	if v != name {
		return fmt.Errorf("DSH_SCENARIO_FS3_EDITOR is %q, want %q", v, name)
	}
	for _, script := range []string{name, name + ".cmd"} {
		data, err := os.ReadFile(filepath.Join(w.gate, "inputs", script))
		if err != nil {
			return fmt.Errorf("the committed editor script %s: %v", script, err)
		}
		if !strings.Contains(string(data), runs) {
			return fmt.Errorf("the committed editor script %s does not run %q:\n%s", script, runs, data)
		}
	}
	return nil
}

// --- inputs grammar refuses ambiguous lines --------------------------------

func (w *ssdWorld) theseInputsFiles(tbl *godog.Table) error {
	dir := ssdT.TempDir()
	for i, row := range tbl.Rows {
		if i == 0 {
			continue
		}
		line, err := strconv.Atoi(row.Cells[2].Value)
		if err != nil {
			return err
		}
		c := ssdCase{name: row.Cells[0].Value, content: strings.ReplaceAll(row.Cells[1].Value, `\n`, "\n"), line: line, reason: row.Cells[3].Value}
		c.path = filepath.Join(dir, c.name+".env")
		if err := os.WriteFile(c.path, []byte(c.content), 0o600); err != nil {
			return err
		}
		w.cases = append(w.cases, c)
	}
	if len(w.cases) != 7 {
		return fmt.Errorf("%d cases, want 7", len(w.cases))
	}
	return nil
}

func (w *ssdWorld) loadEach() error {
	for _, c := range w.cases {
		r, err := ssdRunProbe("load", c.path)
		if err != nil {
			return err
		}
		w.loaded[c.name] = r
	}
	return nil
}

func (w *ssdWorld) eachIsRefused(string) error {
	for _, c := range w.cases {
		r := w.loaded[c.name]
		want := "inputs: " + c.path + ":" + strconv.Itoa(c.line) + ": " + c.reason
		if r.Error != want {
			return fmt.Errorf("%s: inputs.Load error %q, want %q", c.name, r.Error, want)
		}
		if r.HasFile {
			return fmt.Errorf("%s: inputs.Load returned a file with its error: %+v", c.name, r.Entries)
		}
	}
	return nil
}

func (w *ssdWorld) theWellFormedLineDecodes(line string) error {
	const prefix = "DSH_SCENARIO_X='"
	if !strings.HasPrefix(line, prefix) || !strings.HasSuffix(line, "'") {
		return fmt.Errorf("the feature's well-formed line %q is not NAME='VALUE'", line)
	}
	want := line[len(prefix) : len(line)-1]
	for _, eol := range []string{"\n", "\r\n"} {
		p := filepath.Join(ssdT.TempDir(), "ok.env")
		if err := os.WriteFile(p, []byte("# header"+eol+line+eol), 0o600); err != nil {
			return err
		}
		r, err := ssdRunProbe("load", p)
		if err != nil {
			return err
		}
		if r.Error != "" || len(r.Entries) != 1 || r.Entries[0] != (ssdProbeEntry{Name: "DSH_SCENARIO_X", Value: want, Line: 2}) {
			return fmt.Errorf("inputs.Load (eol %q) = %+v %q, want DSH_SCENARIO_X=%q at line 2", eol, r.Entries, r.Error, want)
		}
	}
	return nil
}

// --- one encoding decodes identically everywhere ---------------------------

func (w *ssdWorld) theCommittedFileAndTheHostileFixture(env, hostile string) error {
	if err := w.init(); err != nil {
		return err
	}
	for _, f := range []string{env, hostile} {
		if _, err := os.Stat(filepath.Join(w.gate, "inputs", filepath.FromSlash(f))); err != nil {
			return err
		}
	}
	return nil
}

func (w *ssdWorld) roundTripRuns() error {
	out, code, err := ssdGo(w.gate, true, "test", "-json", "-run", "^TestInputsEncodingRoundTrips$", "./inputs")
	if err != nil {
		return err
	}
	w.rtOut, w.rtCode = out, code
	w.rtEvents, w.rtOutput = map[string]string{}, map[string]string{}
	for _, l := range strings.Split(out, "\n") {
		var ev struct{ Action, Test, Output string }
		if json.Unmarshal([]byte(strings.TrimSpace(l)), &ev) != nil || ev.Test == "" {
			continue
		}
		switch ev.Action {
		case "pass", "fail", "skip":
			w.rtEvents[ev.Test] = ev.Action
		case "output":
			w.rtOutput[ev.Test] += ev.Output
		}
	}
	if code != 0 {
		return fmt.Errorf("go test TestInputsEncodingRoundTrips exit %d:\n%s", code, out)
	}
	if w.rtEvents["TestInputsEncodingRoundTrips"] != "pass" {
		return fmt.Errorf("TestInputsEncodingRoundTrips did not pass (%q):\n%s", w.rtEvents["TestInputsEncodingRoundTrips"], out)
	}
	return nil
}

const ssdRT = "TestInputsEncodingRoundTrips/"

func ssdDecoders() []string {
	d := []string{"sh", "pwsh"}
	if runtime.GOOS == "windows" {
		d = append(d, "powershell.exe")
	}
	return d
}

func (w *ssdWorld) grammarPasses() error {
	if a := w.rtEvents[ssdRT+"grammar"]; a != "pass" {
		return fmt.Errorf("the grammar half is %q, want pass:\n%s", a, w.rtOutput[ssdRT+"grammar"])
	}
	return nil
}

func (w *ssdWorld) everyPresentDecoderAgrees() error {
	for _, d := range ssdDecoders() {
		if w.rtEvents[ssdRT+d] != "pass" {
			continue
		}
		for _, f := range []string{"guarded-dh-s-16.env", "hostile.env"} {
			if a := w.rtEvents[ssdRT+d+"/"+f]; a != "pass" {
				return fmt.Errorf("%s decoding %s is %q, want pass:\n%s", d, f, a, w.rtOutput[ssdRT+d+"/"+f])
			}
		}
	}
	return nil
}

func (w *ssdWorld) theHostShellRan() error {
	own := "sh"
	if runtime.GOOS == "windows" {
		own = "powershell.exe"
	}
	if a := w.rtEvents[ssdRT+own]; a != "pass" {
		return fmt.Errorf("the gate host's own shell decoder %s is %q, want pass:\n%s", own, a, w.rtOutput[ssdRT+own])
	}
	return nil
}

func (w *ssdWorld) absentDecodersAreNamed() error {
	for _, d := range ssdDecoders() {
		switch a := w.rtEvents[ssdRT+d]; a {
		case "pass":
		case "skip":
			if !strings.Contains(w.rtOutput[ssdRT+d], d+" not on PATH") {
				return fmt.Errorf("decoder %s was skipped without naming itself:\n%s", d, w.rtOutput[ssdRT+d])
			}
			ssdT.Logf("decoder %s skipped: not on the gate host's PATH", d)
		default:
			return fmt.Errorf("decoder %s is %q, want pass or a named skip:\n%s", d, a, w.rtOut)
		}
	}
	return nil
}

// --- the driver against a real dsh ----------------------------------------

func (w *ssdWorld) theProgramsAreBuilt(dshTags, drvTags string) error {
	if dshTags != "-tags testhook" || drvTags != "-tags testhook,e2e" {
		return fmt.Errorf("unexpected tags %q %q", dshTags, drvTags)
	}
	if err := w.init(); err != nil {
		return err
	}
	return ssdBuildPrograms()
}

func (w *ssdWorld) makeHome(name string) error {
	w.root = filepath.Join(ssdT.TempDir(), name)
	return home.Ensure(home.New(w.root))
}

func (w *ssdWorld) aTempHome() error { return w.makeHome("home") }

// driver runs the built driver once and checks its exit code.
func (w *ssdWorld) driver(code int, args ...string) (string, error) {
	var h *launcher.Host
	var rerr error
	if err := ssdTry(func(tb testing.TB) {
		h, rerr = launcher.Run(tb, ssdStep, launcher.Program{Argv: append([]string{ssdDriver}, args...), Env: []string{"DSH_BIN=" + ssdDsh}})
	}); err != nil {
		return "", err
	}
	out := h.Stdout.String() + h.Stderr.String()
	w.lastOut = out
	if rerr != nil {
		return out, fmt.Errorf("%v: %v\n%s", args, rerr, out)
	}
	if got := h.Process.ExitCode(); got != code {
		return out, fmt.Errorf("%v: exit %d, want %d\n%s", args, got, code, out)
	}
	return out, nil
}

func (w *ssdWorld) proc(code int, verb string, args ...string) (string, error) {
	return w.driver(code, append([]string{verb, "--home", w.root, "--proc", "p1"}, args...)...)
}

// spawn starts argv (a serve) and waits for its state file.
func (w *ssdWorld) spawn(argv []string, env []string, proc string) (*launcher.Host, error) {
	_ = os.Remove(ssdStatePath(w.root, proc))
	var h *launcher.Host
	if err := ssdTry(func(tb testing.TB) {
		h = launcher.Spawn(tb, launcher.Program{Argv: argv, Env: env})
	}); err != nil {
		return nil, err
	}
	w.served = append(w.served, ssdServe{root: w.root, proc: proc, host: h, env: env})
	ctx, cancel := context.WithTimeout(context.Background(), ssdReady)
	defer cancel()
	if err := procwait.Poll(ctx, func() bool {
		st, err := ssdReadState(w.root, proc)
		if err == nil {
			w.state = st
		}
		return err == nil || h.Await(0)
	}); err != nil || h.Await(0) {
		return nil, fmt.Errorf("serve %s was not ready within %s (%v); stdout:\n%s\nstderr:\n%s", proc, ssdReady, err, h.Stdout.String(), h.Stderr.String())
	}
	return h, nil
}

func (w *ssdWorld) serveOverReplay(proc string, n int) error {
	_, err := w.spawn([]string{ssdDriver, "serve", "--home", w.root, "--proc", proc, "--bin", ssdDsh, "--replay", strconv.Itoa(n)}, []string{"DSH_BIN=" + ssdDsh}, proc)
	if err != nil {
		return err
	}
	if w.state.Proc != proc || w.state.Home != w.root || !strings.HasPrefix(w.state.Addr, "127.0.0.1:") || w.state.DshPid == 0 {
		return fmt.Errorf("serve's state %+v", w.state)
	}
	return nil
}

// stopServes ends every serve a scenario started (After hook).
func (w *ssdWorld) stopServes() {
	for _, s := range w.served {
		if s.host.Await(0) {
			continue
		}
		_, _ = launcher.Run(ssdTB{ssdT}, ssdStep, launcher.Program{Argv: []string{ssdDriver, "kill", "--home", s.root, "--proc", s.proc}, Env: s.env})
		if !s.host.Await(ssdReady) {
			_ = s.host.Stop()
		}
	}
	w.served = nil
}

func (w *ssdWorld) pidPrints() error {
	out, err := w.proc(0, "pid")
	if err != nil {
		return err
	}
	if !regexp.MustCompile(`(?m)^pid=` + strconv.Itoa(w.state.DshPid) + `\s*$`).MatchString(out) {
		return fmt.Errorf("pid printed %q, want pid=%d", out, w.state.DshPid)
	}
	return nil
}

func ssdSessionOf(out string) (string, error) {
	m := ssdSessionRE.FindStringSubmatch(out)
	if m == nil {
		return "", fmt.Errorf("printed %q, want session=<id>", out)
	}
	return m[1], nil
}

func (w *ssdWorld) createPrints() error {
	out, err := w.proc(0, "create", "--text", "first turn")
	if err != nil {
		return err
	}
	for _, k := range []string{"session=", "finish=", "reply="} {
		if !regexp.MustCompile(`(?m)^` + k).MatchString(out) {
			return fmt.Errorf("create printed %q, want a %s line", out, k)
		}
	}
	w.session, err = ssdSessionOf(out)
	return err
}

func (w *ssdWorld) resumePrints() error {
	out, err := w.proc(0, "resume", "--session", w.session, "--text", "next turn")
	if err != nil {
		return err
	}
	if id, err := ssdSessionOf(out); err != nil || id != w.session {
		return fmt.Errorf("resume printed %q, want session=%s", out, w.session)
	}
	return nil
}

func (w *ssdWorld) deleteBeforeCloseRefused() error {
	out, err := w.driver(1, "delete", "--home", w.root, "--session", w.session)
	if err != nil {
		return err
	}
	if !strings.Contains(out, "session/owned") {
		return fmt.Errorf("delete of a held session printed %q, want session/owned", out)
	}
	return w.withStore(func(ctx context.Context, s *sqlite.Store) error {
		r, err := s.OpenRead(ctx, w.session)
		if err != nil {
			return fmt.Errorf("the refused delete changed the session: %v", err)
		}
		return r.Close(ctx)
	})
}

func (w *ssdWorld) closeExits0() error {
	_, err := w.proc(0, "close", "--session", w.session)
	return err
}

func (w *ssdWorld) deletePrints() error {
	out, err := w.driver(0, "delete", "--home", w.root, "--session", w.session)
	if err != nil {
		return err
	}
	if !regexp.MustCompile(`(?m)^deleted=` + regexp.QuoteMeta(w.session) + `\s*$`).MatchString(out) {
		return fmt.Errorf("delete printed %q, want deleted=%s", out, w.session)
	}
	return nil
}

// withStore opens the home's SQLite store (dsh.db) through the session store's API.
func (w *ssdWorld) withStore(f func(ctx context.Context, s *sqlite.Store) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), ssdStep)
	defer cancel()
	s, err := sqlite.OpenHome(ctx, home.New(w.root), sqlite.WithKind("e2e-check"))
	if err != nil {
		return fmt.Errorf("opening dsh.db: %w", err)
	}
	defer s.Close(context.Background())
	return f(ctx, s)
}

// sessionGone checks id has no rows left: unreadable, unlisted, not tombstoned.
func (w *ssdWorld) sessionGone(id string) error {
	return w.withStore(func(ctx context.Context, s *sqlite.Store) error {
		if r, err := s.OpenRead(ctx, id); err == nil {
			_ = r.Close(ctx)
			return fmt.Errorf("session %s is still readable", id)
		} else if !errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("reading session %s: %v, want session/not-found", id, err)
		}
		q := store.Query{Limit: 1000}
		for {
			p, err := s.List(ctx, q)
			if err != nil {
				return err
			}
			for _, sum := range p.Summaries {
				if sum.Header.ID == id {
					return fmt.Errorf("session %s is still listed", id)
				}
			}
			if p.Next == "" {
				break
			}
			q.Cursor = p.Next
		}
		rep, err := s.Check(ctx)
		if err != nil {
			return err
		}
		if slices.Contains(rep.Deleting, id) {
			return fmt.Errorf("session %s is still tombstoned", id)
		}
		if !rep.Clean() {
			return fmt.Errorf("the store check reports damage: %v %v", rep.Integrity, rep.Problems)
		}
		return nil
	})
}

func (w *ssdWorld) theRowsAreGone() error { return w.sessionGone(w.session) }

func (w *ssdWorld) createSeedPrints() error {
	out, err := w.proc(0, "create", "--seed", "--text", "seeded prompt")
	if err != nil {
		return err
	}
	w.seeded, err = ssdSessionOf(out)
	return err
}

func (w *ssdWorld) imagesPrints(n int) error {
	out, err := w.driver(0, "images", "--home", w.root, "--session", w.seeded)
	if err != nil {
		return err
	}
	if got := len(regexp.MustCompile(`(?m)^image=\S`).FindAllString(out, -1)); got != n {
		return fmt.Errorf("images printed %q, want %d image= lines", out, n)
	}
	return nil
}

func (w *ssdWorld) forkPrints() error {
	out, err := w.driver(0, "fork", "--home", w.root, "--session", w.seeded)
	if err != nil {
		return err
	}
	m := regexp.MustCompile(`(?m)^fork=(\S+)\s*$`).FindStringSubmatch(out)
	if m == nil || m[1] == w.seeded || !regexp.MustCompile(`(?m)^session=`+regexp.QuoteMeta(m[1])+`\s*$`).MatchString(out) {
		return fmt.Errorf("fork printed %q, want fork=<new id> and session=<new id>", out)
	}
	return w.withStore(func(ctx context.Context, s *sqlite.Store) error {
		r, err := s.OpenRead(ctx, m[1])
		if err != nil {
			return fmt.Errorf("the fork %s is not in dsh.db: %v", m[1], err)
		}
		return r.Close(ctx)
	})
}

func (w *ssdWorld) largePrints() error {
	out, err := w.driver(0, "large", "--home", w.root)
	if err != nil {
		return err
	}
	w.large, err = ssdSessionOf(out)
	return err
}

func (w *ssdWorld) killPrints() error {
	out, err := w.proc(0, "kill")
	if err != nil {
		return err
	}
	if !regexp.MustCompile(`(?m)^killed=` + strconv.Itoa(w.state.DshPid) + `\s*$`).MatchString(out) {
		return fmt.Errorf("kill printed %q, want killed=%d", out, w.state.DshPid)
	}
	h := w.served[len(w.served)-1].host
	if !h.Await(ssdReady) {
		return fmt.Errorf("serve did not exit within %s of kill; stderr:\n%s", ssdReady, h.Stderr.String())
	}
	return nil
}

// --- STORE-6 seeding ------------------------------------------------------

func (w *ssdWorld) store6CreateCompletes() error {
	out, err := w.driver(0, "create", "--home", w.root, "--proc", "host", "--seed")
	if err != nil {
		return err
	}
	w.seeded, err = ssdSessionOf(out)
	return err
}

func ssdFiles(dir string) []string {
	var out []string
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			out = append(out, p)
		}
		return nil
	})
	return out
}

func (w *ssdWorld) namesHoldBlobs(n int) error {
	if got := ssdFiles(filepath.Join(w.root, "blobs", "v1", attachments.NamesDir)); len(got) != n {
		return fmt.Errorf("blobs/v1/names holds %v, want %d image blobs", got, n)
	}
	return nil
}

func (w *ssdWorld) spillHolds(n int) error {
	dir := filepath.Join(home.New(w.root).Spill(), spill.OwnerDir(w.seeded))
	if got := ssdFiles(dir); len(got) != n {
		return fmt.Errorf("the spill directory %s holds %v, want %d file", dir, got, n)
	}
	if all := ssdFiles(home.New(w.root).Spill()); len(all) != n {
		return fmt.Errorf("spill/ holds %v, want %d file", all, n)
	}
	return nil
}

// ssdImageRefs are the image references of a tool/result record.
func ssdImageRefs(r event.Record) []string {
	var p event.ToolResultPayload
	if json.Unmarshal([]byte(r.Payload), &p) != nil {
		return nil
	}
	var refs []string
	for _, b := range p.Message.Blocks() {
		if b.ToolResult == nil {
			continue
		}
		for _, part := range b.ToolResult.Parts {
			if part.Image != nil {
				refs = append(refs, part.Image.Ref)
			}
		}
	}
	return refs
}

func (w *ssdWorld) dbHoldsTheEvents(images, spilled int) error {
	return w.withStore(func(ctx context.Context, s *sqlite.Store) error {
		r, err := s.OpenRead(ctx, w.seeded)
		if err != nil {
			return err
		}
		defer r.Close(ctx)
		recs, err := r.Read(ctx, 0, 0, store.ReadOptions{})
		if err != nil {
			return err
		}
		var im int
		var spills []string
		for _, rec := range recs {
			if rec.Type != event.ToolResult.Name() {
				continue
			}
			im += len(ssdImageRefs(rec))
			var p event.ToolResultPayload
			if err := json.Unmarshal([]byte(rec.Payload), &p); err != nil {
				return fmt.Errorf("tool/result seq %d payload does not decode: %w", rec.Seq, err)
			}
			if p.Spill != nil && p.Spill.Path != "" {
				spills = append(spills, p.Spill.Path)
			}
		}
		if im != images || len(spills) != spilled {
			return fmt.Errorf("dsh.db holds %d image parts and %d spilled results %v for %s, want %d and %d", im, len(spills), spills, w.seeded, images, spilled)
		}
		// Each spill reference must name a file on disk under spill/<owner>.
		root := home.New(w.root).Spill()
		onDisk := map[string]bool{}
		for _, f := range ssdFiles(filepath.Join(root, spill.OwnerDir(w.seeded))) {
			rel, err := filepath.Rel(root, f)
			if err != nil {
				return err
			}
			onDisk[filepath.ToSlash(rel)] = true
		}
		for _, id := range spills {
			if !onDisk[id] {
				return fmt.Errorf("spill reference %q in dsh.db names no file under %s (found %v)", id, filepath.Join(root, spill.OwnerDir(w.seeded)), onDisk)
			}
		}
		return nil
	})
}

func (w *ssdWorld) imagesListsBoth() error {
	out, err := w.driver(0, "images", "--home", w.root, "--session", w.seeded)
	if err != nil {
		return err
	}
	ms := regexp.MustCompile(`(?m)^image=(.+?)\s*$`).FindAllStringSubmatch(out, -1)
	if len(ms) != 2 || ms[0][1] == ms[1][1] {
		return fmt.Errorf("images printed %q, want two distinct image= lines", out)
	}
	for _, m := range ms {
		p := m[1]
		if !filepath.IsAbs(p) {
			return fmt.Errorf("image path %s is not absolute", p)
		}
		if rel, err := filepath.Rel(w.root, p); err != nil || strings.HasPrefix(rel, "..") {
			return fmt.Errorf("image path %s is not in the home %s", p, w.root)
		}
		if _, err := os.Stat(p); err != nil {
			return fmt.Errorf("image %s: %v", p, err)
		}
	}
	return nil
}

// --- interrupted chunked delete ---------------------------------------------

func (w *ssdWorld) aSessionWrittenByLarge(string) error { return w.largePrints() }

func (w *ssdWorld) deleteBeginPrintsChunk() error {
	out, err := w.driver(0, "delete-begin", "--home", w.root, "--session", w.large)
	if err != nil {
		return err
	}
	if !regexp.MustCompile(`(?m)^chunk=1\s*$`).MatchString(out) {
		return fmt.Errorf("delete-begin printed %q, want chunk=1", out)
	}
	m := regexp.MustCompile(`(?m)^worker=(\d+)\s*$`).FindStringSubmatch(out)
	if m == nil {
		return fmt.Errorf("delete-begin printed %q, want worker=<pid>", out)
	}
	w.worker, _ = strconv.Atoi(m[1])
	return nil
}

func (w *ssdWorld) killTerminatesTheWorker() error {
	out, err := w.driver(0, "kill", "--home", w.root, "--proc", "host")
	if err != nil {
		return err
	}
	if !regexp.MustCompile(`(?m)^worker=` + strconv.Itoa(w.worker) + `\s*$`).MatchString(out) {
		return fmt.Errorf("kill printed %q, want worker=%d", out, w.worker)
	}
	return nil
}

func (w *ssdWorld) theWorkerIsGone() error {
	ctx, cancel := context.WithTimeout(context.Background(), ssdStep)
	defer cancel()
	if err := procwait.Poll(ctx, func() bool { return subprocesstest.Exited(w.worker) }); err != nil {
		return fmt.Errorf("worker %d still runs after kill: %v", w.worker, err)
	}
	rec := filepath.Join(filepath.Clean(w.root)+".driver", "delete-"+w.large+".json")
	if _, err := os.Stat(rec); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("the killed worker's record %s remains: %v", rec, err)
	}
	return nil
}

// withRawDB opens dsh.db read-only through database/sql, bypassing sqlite.OpenHome:
// OpenHome finishes every pending deletion before it returns (DH-ADR-STORE-7), so
// it cannot observe what an interrupted deletion left, nor tell whether a later
// delete or this check removed it. The read-only connection runs no recovery.
func (w *ssdWorld) withRawDB(f func(ctx context.Context, db *sql.DB) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), ssdStep)
	defer cancel()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Join(w.root, "dsh.db"))+"?mode=ro")
	if err != nil {
		return fmt.Errorf("opening dsh.db read-only: %w", err)
	}
	defer db.Close()
	return f(ctx, db)
}

// largeRows reads the large session's sessions row (uid, state; found false when
// the row is gone) and its events count, without recovery.
func (w *ssdWorld) largeRows(ctx context.Context, db *sql.DB) (uid int64, state string, events int64, found bool, err error) {
	err = db.QueryRowContext(ctx, `SELECT uid, state FROM sessions WHERE id = ?`, w.large).Scan(&uid, &state)
	if errors.Is(err, sql.ErrNoRows) {
		uid, found, err = w.largeUID, false, nil
	} else if err != nil {
		return 0, "", 0, false, err
	} else {
		found = true
	}
	if uid == 0 {
		return uid, state, 0, found, nil
	}
	err = db.QueryRowContext(ctx, `SELECT count(*) FROM events WHERE session = ?`, uid).Scan(&events)
	return uid, state, events, found, err
}

func (w *ssdWorld) dbHoldsRemainingRows() error {
	return w.withRawDB(func(ctx context.Context, db *sql.DB) error {
		var ic string
		if err := db.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&ic); err != nil {
			return fmt.Errorf("integrity_check after the kill: %w", err)
		}
		if ic != "ok" {
			return fmt.Errorf("integrity_check after the kill reports %q", ic)
		}
		uid, state, n, found, err := w.largeRows(ctx, db)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("session %s has no sessions row after the kill: the deletion was not interrupted", w.large)
		}
		if state != "deleting" {
			return fmt.Errorf("session %s state %q after the kill, want deleting (tombstoned at the first chunk)", w.large, state)
		}
		if n <= 0 || n >= ssdLargeEvents {
			return fmt.Errorf("session %s holds %d events after the kill, want 0 < n < %d (some chunks committed, some left)", w.large, n, ssdLargeEvents)
		}
		w.largeUID, w.largeLeft = uid, n
		return nil
	})
}

func (w *ssdWorld) followingDeleteRuns() error {
	out, err := w.driver(1, "delete", "--home", w.root, "--session", w.large)
	w.deleteOut = out
	return err
}

func (w *ssdWorld) deleteRemovedTheRest() error {
	// Read raw first: an OpenHome here would itself finish a deletion the delete
	// left, hiding whether the delete removed the rows.
	if err := w.withRawDB(func(ctx context.Context, db *sql.DB) error {
		_, state, n, found, err := w.largeRows(ctx, db)
		if err != nil {
			return err
		}
		if found || n != 0 {
			return fmt.Errorf("after the following delete session %s still has its row (%v, state %q) and %d of %d remaining events", w.large, found, state, n, w.largeLeft)
		}
		return nil
	}); err != nil {
		return err
	}
	if sp := ssdFiles(filepath.Join(home.New(w.root).Spill(), spill.OwnerDir(w.large))); len(sp) != 0 {
		return fmt.Errorf("spill files of the deleted session remain: %v", sp)
	}
	if err := w.sessionGone(w.large); err != nil {
		return err
	}
	return w.withStore(func(ctx context.Context, s *sqlite.Store) error {
		rep, err := s.Check(ctx)
		if err != nil {
			return err
		}
		if !rep.Clean() {
			return fmt.Errorf("the store check after the delete reports damage: %v %v", rep.Integrity, rep.Problems)
		}
		return nil
	})
}

func (w *ssdWorld) deleteReports(code string) error {
	if !strings.Contains(w.deleteOut, code) {
		return fmt.Errorf("the following delete printed %q, want %s", w.deleteOut, code)
	}
	return nil
}

// --- templates run through the gate host's shell ---------------------------

func (w *ssdWorld) theStandinInstalled(tags, name string) error {
	if tags != "-tags e2e" {
		return fmt.Errorf("unexpected stand-in tags %q", tags)
	}
	ssdStandinOnce.Do(func() {
		ssdStandinErr = ssdTry(func(tb testing.TB) { ssdStandin = launcher.Build(tb, w.mod, ssdStandinPkg, "e2e") })
	})
	if ssdStandinErr != nil {
		return ssdStandinErr
	}
	data, err := os.ReadFile(ssdStandin)
	if err != nil {
		return err
	}
	w.stub = ssdT.TempDir()
	return os.WriteFile(filepath.Join(w.stub, name+filepath.Ext(ssdStandin)), data, 0o700)
}

func (w *ssdWorld) aHostileTempHome() error { return w.makeHome("a home & (x)") }

// shellArgv runs line through the gate host's shell: sh -c, or cmd /d /c on a
// batch file holding it (cmd parses a batch line as a typed one).
func ssdShellArgv(line string) ([]string, error) {
	if runtime.GOOS != "windows" {
		sh, err := exec.LookPath("sh")
		return []string{sh, "-c", line}, err
	}
	bat := filepath.Join(ssdT.TempDir(), "line.cmd")
	if err := os.WriteFile(bat, []byte("@echo off\r\n"+line+"\r\n@exit /b %errorlevel%\r\n"), 0o600); err != nil {
		return nil, err
	}
	cmd, err := exec.LookPath("cmd")
	return []string{cmd, "/d", "/c", bat}, err
}

func (w *ssdWorld) expand(name string, vars map[string]string) (string, error) {
	v, ok := w.tm[name]
	if !ok {
		return "", fmt.Errorf("%s is not in guarded-dh-s-16.env", name)
	}
	w.ran[name] = true
	vars["home"] = w.root
	for k, x := range vars {
		v = strings.ReplaceAll(v, "{"+k+"}", x)
	}
	if p := ssdPlaceRE.FindString(v); p != "" {
		return "", fmt.Errorf("%s leaves %s unexpanded: %s", name, p, v)
	}
	if f, _, _ := strings.Cut(v, " "); f != "dsh-scenario-driver" || strings.Contains(v, filepath.Dir(ssdDriver)) {
		return "", fmt.Errorf("%s does not run the driver by name: %s", name, v)
	}
	return v, nil
}

func (w *ssdWorld) shellEnv() []string {
	sep := string(os.PathListSeparator)
	return []string{
		"PATH=" + filepath.Dir(ssdDriver) + sep + w.stub + sep + os.Getenv("PATH"),
		"DSH_BIN=" + ssdDsh,
		"STANDIN_FIXTURE=" + filepath.Join(w.mod, "internal", "llm", "provider", "claudecode", "testdata", "text.jsonl"),
		"STANDIN_RECORD=" + w.record,
	}
}

// resolve finds the first file named argv0 along the PATH in env, the way the
// shell the template runs under does.
func ssdResolve(env []string, argv0 string) string {
	names := []string{argv0}
	if runtime.GOOS == "windows" {
		names = []string{argv0 + ".exe", argv0}
	}
	for _, kv := range env {
		p, ok := strings.CutPrefix(kv, "PATH=")
		if !ok {
			continue
		}
		for _, dir := range filepath.SplitList(p) {
			for _, n := range names {
				if fi, err := os.Stat(filepath.Join(dir, n)); err == nil && fi.Mode().IsRegular() {
					return filepath.Join(dir, n)
				}
			}
		}
	}
	return ""
}

func (w *ssdWorld) record1(name, line, out string, served bool) {
	argv0, _, _ := strings.Cut(line, " ")
	w.done[name] = ssdRun{resolved: ssdResolve(w.shellEnv(), argv0), line: out, served: served}
}

func (w *ssdWorld) step(name string, vars map[string]string, want string) (string, error) {
	line, err := w.expand(name, vars)
	if err != nil {
		return "", err
	}
	argv, err := ssdShellArgv(line)
	if err != nil {
		return "", err
	}
	var h *launcher.Host
	var rerr error
	if err := ssdTry(func(tb testing.TB) {
		h, rerr = launcher.Run(tb, ssdStep, launcher.Program{Argv: argv, Env: w.shellEnv()})
	}); err != nil {
		return "", err
	}
	out := h.Stdout.String() + h.Stderr.String()
	if rerr != nil || h.Process.ExitCode() != 0 {
		return out, fmt.Errorf("%s: %s: %v exit %d\n%s", name, line, rerr, h.Process.ExitCode(), out)
	}
	m := regexp.MustCompile(`(?m)^` + want + `.*$`).FindString(out)
	if m == "" {
		return out, fmt.Errorf("%s printed %q, want a line %s", name, out, want)
	}
	w.record1(name, line, strings.TrimRight(m, "\r"), false)
	return out, nil
}

func (w *ssdWorld) serveTemplate(name, proc string, vars map[string]string) (*launcher.Host, error) {
	line, err := w.expand(name, vars)
	if err != nil {
		return nil, err
	}
	argv, err := ssdShellArgv(line)
	if err != nil {
		return nil, err
	}
	h, err := w.spawn(argv, w.shellEnv(), proc)
	if err != nil {
		return nil, err
	}
	w.record1(name, line, "", true)
	return h, nil
}

func (w *ssdWorld) stopped(h *launcher.Host) error {
	if !h.Await(ssdReady) {
		return fmt.Errorf("serve did not exit within %s of the kill template; stderr:\n%s", ssdReady, h.Stderr.String())
	}
	return nil
}

func (w *ssdWorld) eachTemplateRuns() error {
	data, err := os.ReadFile(filepath.Join(w.gate, "inputs", "guarded-dh-s-16.env"))
	if err != nil {
		return err
	}
	w.tm = map[string]string{}
	for _, m := range regexp.MustCompile(`(?m)^(DSH_SCENARIO_\w+)='([^']*)'\r?$`).FindAllStringSubmatch(string(data), -1) {
		w.tm[m[1]] = m[2]
	}
	w.record = ssdT.TempDir()
	w.ws = filepath.Join(ssdT.TempDir(), "work space")
	if err := os.MkdirAll(w.ws, 0o700); err != nil {
		return err
	}
	none := map[string]string{}
	with := func(kv ...string) map[string]string {
		m := map[string]string{}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}

	// DH-E-STORE-1 on proc a.
	a, err := w.serveTemplate("DSH_SCENARIO_STORE1_START", "a", with("proc", "a"))
	if err != nil {
		return err
	}
	if _, err := w.step("DSH_SCENARIO_STORE1_PID", with("proc", "a"), `pid=\d+`); err != nil {
		return err
	}
	out, err := w.step("DSH_SCENARIO_STORE1_CREATE", with("proc", "a"), `session=`)
	if err != nil {
		return err
	}
	id, err := ssdSessionOf(out)
	if err != nil {
		return err
	}
	if _, err := w.step("DSH_SCENARIO_STORE1_RESUME", with("proc", "a", "session", id), `session=`); err != nil {
		return err
	}
	if _, err := w.step("DSH_SCENARIO_STORE1_BEGIN", with("proc", "a", "session", id), `turn-start-seq=\d+`); err != nil {
		return err
	}
	if _, err := w.step("DSH_SCENARIO_STORE1_KILL", with("proc", "a"), `killed=\d+`); err != nil {
		return err
	}
	if err := w.stopped(a); err != nil {
		return err
	}

	// DH-E-STORE-6 on proc host.
	host, err := w.serveTemplate("DSH_SCENARIO_STORE6_START", "host", none)
	if err != nil {
		return err
	}
	out, err = w.step("DSH_SCENARIO_STORE6_CREATE", none, `session=`)
	if err != nil {
		return err
	}
	seeded, err := ssdSessionOf(out)
	if err != nil {
		return err
	}
	if out, err := w.step("DSH_SCENARIO_STORE6_IMAGES", with("session", seeded), `image=`); err != nil {
		return err
	} else if strings.Count(out, "image=") != 2 {
		return fmt.Errorf("STORE6_IMAGES printed %q, want two image= lines", out)
	}
	if _, err := w.step("DSH_SCENARIO_STORE6_FORK", with("session", seeded), `fork=\S+`); err != nil {
		return err
	}
	out, err = w.step("DSH_SCENARIO_STORE6_LARGE", none, `session=`)
	if err != nil {
		return err
	}
	large, err := ssdSessionOf(out)
	if err != nil {
		return err
	}
	if _, err := w.step("DSH_SCENARIO_STORE6_DELETE", with("session", large), `deleted=`+regexp.QuoteMeta(large)); err != nil {
		return err
	}
	out, err = w.step("DSH_SCENARIO_STORE6_LARGE", none, `session=`)
	if err != nil {
		return err
	}
	big, err := ssdSessionOf(out)
	if err != nil {
		return err
	}
	if _, err := w.step("DSH_SCENARIO_STORE6_DELETE_BEGIN", with("session", big), `chunk=1`); err != nil {
		return err
	}
	if _, err := w.step("DSH_SCENARIO_STORE6_KILL", none, `killed=\d+`); err != nil {
		return err
	}
	if err := w.stopped(host); err != nil {
		return err
	}

	// DH-E-STORE-2 on proc host: the claude-code route over the stand-in on PATH.
	s2 := with("workspace", w.ws, "route", "claude-code", "model", "sonnet")
	host, err = w.serveTemplate("DSH_SCENARIO_STORE2_START", "host", s2)
	if err != nil {
		return err
	}
	out, err = w.step("DSH_SCENARIO_STORE2_PROMPT", with("session", "", "prompt", "alpha one"), `session=`)
	if err != nil {
		return err
	}
	prompted, err := ssdSessionOf(out)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), ssdStep)
	defer cancel()
	var reqs string
	var rerr error
	if err := procwait.Poll(ctx, func() bool {
		reqs, rerr = w.step("DSH_SCENARIO_STORE2_REQUEST", with("session", prompted), `\{`)
		return rerr == nil
	}); err != nil {
		return fmt.Errorf("STORE2_REQUEST never listed a request of %s: %v (last: %v)", prompted, err, rerr)
	}
	for _, l := range strings.Split(strings.TrimSpace(reqs), "\n") {
		if l = strings.TrimSpace(l); l != "" && !json.Valid([]byte(l)) {
			return fmt.Errorf("STORE2_REQUEST printed a line that is no JSON document: %q", l)
		}
	}
	if !strings.Contains(reqs, "alpha one") {
		return fmt.Errorf("STORE2_REQUEST does not carry the prompt: %s", reqs)
	}
	if _, err := w.step("DSH_SCENARIO_STORE2_KILL", none, `killed=\d+`); err != nil {
		return err
	}
	if err := w.stopped(host); err != nil {
		return err
	}
	host, err = w.serveTemplate("DSH_SCENARIO_STORE2_START", "host", s2)
	if err != nil {
		return err
	}
	if _, err := w.step("DSH_SCENARIO_STORE2_RESUME", with("session", prompted), `session=`+regexp.QuoteMeta(prompted)); err != nil {
		return err
	}
	if _, err := w.step("DSH_SCENARIO_STORE2_KILL", none, `killed=\d+`); err != nil {
		return err
	}
	if err := w.stopped(host); err != nil {
		return err
	}
	_, err = w.step("DSH_SCENARIO_STORE2_DELETE", with("session", prompted), `deleted=`+regexp.QuoteMeta(prompted))
	return err
}

func (w *ssdWorld) theDriverIsFoundWithoutAPath() error {
	if len(w.ran) == 0 {
		return errors.New("no template ran")
	}
	for name := range w.ran {
		r, ok := w.done[name]
		if !ok {
			return fmt.Errorf("%s ran but never exited 0 with its documented line", name)
		}
		if r.resolved == "" {
			return fmt.Errorf("%s: its bare argv[0] does not resolve through the PATH it ran with", name)
		}
		if filepath.Dir(r.resolved) != filepath.Dir(ssdDriver) {
			return fmt.Errorf("%s resolved its driver to %s, want the built driver in %s", name, r.resolved, filepath.Dir(ssdDriver))
		}
		if r.line == "" && !r.served {
			return fmt.Errorf("%s recorded no documented line", name)
		}
	}
	return nil
}

func (w *ssdWorld) everyStoreTemplateRan(string) error {
	n := 0
	for name := range w.tm {
		if !strings.HasPrefix(name, "DSH_SCENARIO_STORE") {
			continue
		}
		n++
		if !w.ran[name] {
			return fmt.Errorf("%s was not run", name)
		}
	}
	if n != 20 {
		return fmt.Errorf("%d STORE templates in the file, want 20", n)
	}
	return nil
}

// --- driver absent from release builds -------------------------------------

func (w *ssdWorld) cmdDsh(pkg string) error {
	if err := w.init(); err != nil {
		return err
	}
	_, err := os.Stat(filepath.Join(w.mod, filepath.FromSlash(pkg)))
	return err
}

func (w *ssdWorld) goListWithoutTags() error {
	out, code, err := ssdGo(w.mod, false, "list", "-deps", "-tags=", "./cmd/dsh")
	if err != nil || code != 0 {
		return fmt.Errorf("go list -deps ./cmd/dsh: %v exit %d\n%s", err, code, out)
	}
	w.listDeps = out
	return nil
}

func (w *ssdWorld) theStoreIsListed() error {
	if !strings.Contains(w.listDeps, dshbin.Module+"/internal/session/store") {
		return fmt.Errorf("go list printed no dsh session store dependency:\n%s", w.listDeps)
	}
	return nil
}

func (w *ssdWorld) noDriverListed(pkg string) error {
	for _, l := range strings.Split(w.listDeps, "\n") {
		if strings.Contains(l, pkg) {
			return fmt.Errorf("the release dsh links %s (INV-G3)", strings.TrimSpace(l))
		}
	}
	return nil
}

func (w *ssdWorld) taggedListHasIt(string) error {
	out, code, err := ssdGo(w.mod, false, "list", "-deps", "-tags=testhook,e2e", ssdDriverPkg)
	if err != nil || code != 0 {
		return fmt.Errorf("go list -deps -tags testhook,e2e: %v exit %d\n%s", err, code, out)
	}
	if !strings.Contains(out, dshbin.Module+"/internal/testkit/scenariodriver\n") && !strings.Contains(out, dshbin.Module+"/internal/testkit/scenariodriver\r\n") {
		return fmt.Errorf("the tagged driver command does not list internal/testkit/scenariodriver:\n%s", out)
	}
	return nil
}

func InitializeScenario_scenario_inputs_and_dispatch_store_scenario_driver(ctx *godog.ScenarioContext) {
	w := newSsdWorld()
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		w.stopServes()
		return c, nil
	})

	ctx.Step(`^the scenario sources of DH-E-STORE-1, STORE-2, STORE-6 and DH-E-FS-3 and the committed "([^"]*)"$`, w.theScenarioSources)
	ctx.Step(`^guarded\.Inputs derives the needed names and inputs\.Load decodes the file$`, w.deriveAndLoad)
	ctx.Step(`^guarded\.Inputs derives 20 STORE names and DSH_SCENARIO_FS3_EDITOR$`, w.derivesTwentyStoreNamesAndTheEditor)
	ctx.Step(`^every derived STORE name and DSH_SCENARIO_FS3_EDITOR has exactly one entry$`, w.everyDerivedNameHasOneEntry)
	ctx.Step(`^the derived FS-3 profile settings owned by the G6 filesystem-profile workstream have no entry$`, w.g6SettingsHaveNoEntry)
	ctx.Step(`^no entry is unneeded$`, w.noEntryIsUnneeded)
	ctx.Step(`^each STORE value's first word is "([^"]*)" and names no machine path$`, w.storeValuesRunTheDriver)
	ctx.Step(`^DSH_SCENARIO_FS3_EDITOR is "([^"]*)", a committed editor script for sh and cmd that runs "([^"]*)"$`, w.theEditorIsTheCommittedScript)

	ctx.Step(`^these inputs files:$`, w.theseInputsFiles)
	ctx.Step(`^inputs\.Load decodes each$`, w.loadEach)
	ctx.Step(`^each is refused with "([^"]*)" and no decoded file$`, w.eachIsRefused)
	ctx.Step(`^the well-formed line "(.*)" decodes to the bytes between the quotes$`, w.theWellFormedLineDecodes)

	ctx.Step(`^the committed "([^"]*)" and the hostile-value fixture "([^"]*)"$`, w.theCommittedFileAndTheHostileFixture)
	ctx.Step(`^TestInputsEncodingRoundTrips decodes them with inputs\.Load, sh and the inputs\.ps1 loop$`, w.roundTripRuns)
	ctx.Step(`^the grammar half passes for both files$`, w.grammarPasses)
	ctx.Step(`^every decoder on the gate host yields identical name/value bytes for both files$`, w.everyPresentDecoderAgrees)
	ctx.Step(`^the gate host's own shell decoder ran$`, w.theHostShellRan)
	ctx.Step(`^any decoder absent from the gate host is reported skipped by name$`, w.absentDecodersAreNamed)

	ctx.Step(`^dsh built with "([^"]*)" and the driver built with "([^"]*)" into a temp dir$`, w.theProgramsAreBuilt)
	ctx.Step(`^a temp home$`, w.aTempHome)
	ctx.Step(`^the driver runs "serve" on proc "([^"]*)" over an llm\.replay script of (\d+) replies$`, w.serveOverReplay)
	ctx.Step(`^"pid" prints "pid=<the dsh pid>" and exits 0$`, w.pidPrints)
	ctx.Step(`^"create" prints "session=", "finish=" and "reply=" and exits 0$`, w.createPrints)
	ctx.Step(`^"resume" of the session prints "session=" and exits 0$`, w.resumePrints)
	ctx.Step(`^"delete" of the session before "close" exits 1 with "session/owned"$`, w.deleteBeforeCloseRefused)
	ctx.Step(`^"close" of the session exits 0$`, w.closeExits0)
	ctx.Step(`^"delete" of the session prints "deleted=<id>" and exits 0$`, w.deletePrints)
	ctx.Step(`^the session's rows are gone from dsh\.db$`, w.theRowsAreGone)
	ctx.Step(`^"create --seed" prints "session=" and exits 0$`, w.createSeedPrints)
	ctx.Step(`^"images" of the seeded session prints (\d+) "image=" lines and exits 0$`, w.imagesPrints)
	ctx.Step(`^"fork" of the seeded session prints "fork=<id>" and "session=<id>" and exits 0$`, w.forkPrints)
	ctx.Step(`^"large" prints "session=" and exits 0$`, w.largePrints)
	ctx.Step(`^"kill" prints "killed=<the dsh pid>", exits 0 and the serve exits$`, w.killPrints)

	ctx.Step(`^the driver's STORE-6 "create --seed" completes$`, w.store6CreateCompletes)
	ctx.Step(`^"blobs/v1/names/" holds (\d+) image blobs$`, w.namesHoldBlobs)
	ctx.Step(`^the session's "spill/" directory holds (\d+) file$`, w.spillHolds)
	ctx.Step(`^dsh\.db holds (\d+) image-part events and (\d+) spilled tool-result event for the session$`, w.dbHoldsTheEvents)
	ctx.Step(`^"images" lists both image blobs as distinct absolute paths that exist$`, w.imagesListsBoth)

	ctx.Step(`^a session written by "([^"]*)"$`, w.aSessionWrittenByLarge)
	ctx.Step(`^"delete-begin" of that session prints "chunk=1" and "worker=<pid>"$`, w.deleteBeginPrintsChunk)
	ctx.Step(`^"kill" terminates the worker$`, w.killTerminatesTheWorker)
	ctx.Step(`^the worker is gone$`, w.theWorkerIsGone)
	ctx.Step(`^dsh\.db, read without recovery, opens cleanly and still holds the tombstoned session's remaining rows$`, w.dbHoldsRemainingRows)
	ctx.Step(`^a following "delete" of that session runs$`, w.followingDeleteRuns)
	ctx.Step(`^it removes the remaining rows from dsh\.db and leaves no spill files$`, w.deleteRemovedTheRest)
	ctx.Step(`^it reports "([^"]*)" for the already tombstoned session$`, w.deleteReports)

	ctx.Step(`^the claude stand-in built with "([^"]*)" installed as "([^"]*)" in a stub directory$`, w.theStandinInstalled)
	ctx.Step(`^a temp home whose path holds a space and shell metacharacters$`, w.aHostileTempHome)
	ctx.Step(`^each START/verb template of "guarded-dh-s-16\.env" is run, placeholders expanded, through the gate host's shell with the driver directory first on PATH$`, w.eachTemplateRuns)
	ctx.Step(`^the driver is found without a path and every verb exits 0 with its documented line$`, w.theDriverIsFoundWithoutAPath)
	ctx.Step(`^every STORE template of "([^"]*)" was run$`, w.everyStoreTemplateRan)

	ctx.Step(`^"([^"]*)"$`, w.cmdDsh)
	ctx.Step(`^go list -deps runs without tags$`, w.goListWithoutTags)
	ctx.Step(`^the dsh session store is listed$`, w.theStoreIsListed)
	ctx.Step(`^no "([^"]*)" package is listed$`, w.noDriverListed)
	ctx.Step(`^go list -deps of the driver command with "([^"]*)" does list it$`, w.taggedListHasIt)
}

func TestE2E_scenario_inputs_and_dispatch_store_scenario_driver(t *testing.T) {
	ssdT = t
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_scenario_inputs_and_dispatch_store_scenario_driver,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"scenario_inputs_and_dispatch_store_scenario_driver.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the store scenario driver scenarios failed")
	}
}
