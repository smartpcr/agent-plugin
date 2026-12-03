//go:build e2e

package e2e

// Stage 6.7 "Office Documents through LibreOffice" (DH-S-36, DH-D-MEDIA-1..4,
// DH-D-CONTEXT-8, TC-23).
//
// Every scenario drives the impl's real code. The office tools are the real
// office/tools Set over the real office/core service, office/raster and the
// office/soffice engine; workspace writes go through world/fs/ops. The
// missing-LibreOffice scenario uses the real PATH lookup over an empty PATH
// (the PATH seam) with no platform install locations. The conversion scenario
// runs service:fake-soffice (internal/testkit/fakesoffice), built once into the
// suite's t.TempDir(). The skill scenario builds the skill catalogue from the
// embedded Office provider and compares it with the impl's committed golden,
// internal/context/skill/office/testdata/skill/office.golden, and reads the
// held-open register (tools/harness-gate/closure/obligations.go) and the
// DH-S-36 evidence record for H-11.

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	skilloffice "github.com/smartpcr/agent-plugin/src/harness/internal/context/skill/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office/raster"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office/soffice"
	officetools "github.com/smartpcr/agent-plugin/src/harness/internal/media/office/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakesoffice"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/ops"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

// odlFakeSoffice is service:fake-soffice, built once into the suite's TempDir.
var odlFakeSoffice string

const (
	// odlNoise is how much the fake prints before converting: a chatty soffice.
	odlNoise = 1 << 20
	// odlTailBytes is the engine's tail bound for the conversion scenario.
	odlTailBytes = 2 << 10
)

// ---------------------------------------------------------------------------
// Tool-run plumbing: a fixed workspace and a step view for one model route.
// ---------------------------------------------------------------------------

type odlDirs struct{ root string }

func (d odlDirs) Access(session.ID) (workdir.Access, error) { return d, nil }
func (d odlDirs) Current() (workdir.WorkingDirectory, error) {
	return workdir.WorkingDirectory{Path: d.root, Root: d.root}, nil
}
func (d odlDirs) Path() (string, error) { return d.root, nil }
func (d odlDirs) Root() (string, error) { return d.root, nil }

type odlView struct{ route vocab.RouteID }

func (v odlView) Target() htools.Target {
	return htools.Target{Model: agent.ModelSelection{Route: v.route}}
}
func (odlView) Tools() []*htools.Declaration              { return nil }
func (odlView) Lookup(string) (*htools.Declaration, bool) { return nil, false }
func (odlView) Release()                                  {}
func (odlView) Append(context.Context, event.Draft) (event.Receipt, error) {
	return event.Receipt{}, nil
}
func (odlView) Flush(context.Context) (event.Offset, error) { return 0, nil }

func odlRun(route vocab.RouteID) htools.Run {
	r := htools.Run{CallID: "c1", Agent: agent.Ref{Session: "s1"}}
	return r.WithDisclosure(odlView{route}, odlView{route})
}

// ---------------------------------------------------------------------------
// Scenario state.
// ---------------------------------------------------------------------------

type odlState struct {
	mu       sync.Mutex
	dirs     []string
	closers  []func()
	statuses []office.Status
	runs     []soffice.Run

	ws     string
	record string
	env    subprocess.Env
	look   func(string, subprocess.Env) (string, error)
	path   string // configured soffice path; "" looks on PATH
	set    *officetools.Set

	convertErr error
	renderErr  error
	convertOut string

	registry *skill.Service
	catalog  string
	entries  []string
}

func (s *odlState) tempDir() (string, error) {
	d, err := os.MkdirTemp("", "dsh-odl-*")
	if err != nil {
		return "", err
	}
	s.dirs = append(s.dirs, d)
	return d, nil
}

func (s *odlState) close() {
	for i := len(s.closers) - 1; i >= 0; i-- {
		s.closers[i]()
	}
	for _, d := range s.dirs {
		os.RemoveAll(d)
	}
}

func (s *odlState) publish(x office.Status) {
	s.mu.Lock()
	s.statuses = append(s.statuses, x)
	s.mu.Unlock()
}
func (s *odlState) observe(x soffice.Run) { s.mu.Lock(); s.runs = append(s.runs, x); s.mu.Unlock() }

func (s *odlState) lastStatus() (office.Status, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.statuses) == 0 {
		return office.Status{}, false
	}
	return s.statuses[len(s.statuses)-1], true
}

// buildTools wires the real office service (soffice engine, raster, core) and
// the office tools over a fresh workspace, attachment store and catalogue.
func (s *odlState) buildTools(fakeEnv []string) error {
	engineHome, err := s.tempDir()
	if err != nil {
		return err
	}
	cacheDir, err := s.tempDir()
	if err != nil {
		return err
	}
	env := s.env
	if fakeEnv != nil {
		env = append(subprocess.Env{}, fakeEnv...)
	}
	e, err := soffice.New(soffice.Options{
		Config:    soffice.Config{Path: s.path},
		Env:       env,
		LookPath:  s.look,
		Locations: []string{},
		Home:      engineHome,
		TailBytes: odlTailBytes,
		Publish:   s.publish,
		Observe:   s.observe,
		Plan:      soffice.SandboxPlanner(&sandboxtest.Resolver{UnconfinedKinds: []string{soffice.HelperKind}}, nil, soffice.ConfinementOff),
	})
	if err != nil {
		return fmt.Errorf("soffice.New: %w", err)
	}
	r, err := raster.New(raster.Options{Exporter: e})
	if err != nil {
		return fmt.Errorf("raster.New: %w", err)
	}
	svc, err := core.New(core.Options{Engine: e, Dir: cacheDir, Rasterizer: r})
	if err != nil {
		return fmt.Errorf("core.New: %w", err)
	}
	s.closers = append(s.closers, func() { svc.Close() })

	if s.ws, err = s.tempDir(); err != nil {
		return err
	}
	hd, err := s.tempDir()
	if err != nil {
		return err
	}
	l := home.New(hd)
	if err := home.Ensure(l); err != nil {
		return err
	}
	blobs, err := blob.New(l)
	if err != nil {
		return err
	}
	att, err := attachments.New(blobs, attachments.Config{})
	if err != nil {
		return err
	}
	cat, err := llm.NewCatalogue("v/eyes",
		llm.Entry{ID: "v/eyes", Route: "v", Model: "eyes", Wire: llm.WireOpenAIChat, DisplayName: "Eyes", ContextWindow: 1000,
			Images: llm.ImageBudget{MaxImages: 8, MaxBytes: 1 << 20, MaxEdge: 2048}},
		llm.Entry{ID: "v/text", Route: "v", Model: "text", Wire: llm.WireOpenAIChat, DisplayName: "Text", ContextWindow: 1000})
	if err != nil {
		return err
	}
	c := cordis.New()
	s.closers = append(s.closers, c.Dispose)
	wd := odlDirs{s.ws}
	o := ops.New(c, local.New(), &sandboxtest.Resolver{Default: sandbox.WorkspaceWrite, Workdir: wd}, ops.Options{Workdir: wd})
	s.set = officetools.New(officetools.Options{
		Ops:       o,
		Service:   func() (office.Service, bool) { return svc, true },
		Store:     func() (*attachments.Store, bool) { return att, true },
		Catalogue: func() *llm.Catalogue { return cat },
	})
	return nil
}

func odlWriteDOCX(path string) error {
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	w, err := zw.Create("word/document.xml")
	if err != nil {
		return err
	}
	if _, err := w.Write([]byte("<w:document/>")); err != nil {
		return err
	}
	if err := zw.Close(); err != nil {
		return err
	}
	return os.WriteFile(path, b.Bytes(), 0o600)
}

// ---------------------------------------------------------------------------
// Scenario: Missing LibreOffice is a typed refusal.
// ---------------------------------------------------------------------------

func (s *odlState) noSofficeOnPath() error {
	empty, err := s.tempDir()
	if err != nil {
		return err
	}
	// The PATH seam: the real lookup over a PATH holding only an empty
	// directory; no configured path and no platform install locations.
	s.env = subprocess.Env{"PATH=" + empty}
	s.look = nil
	s.path = ""
	if p, err := subprocess.Lookup("soffice", s.env); err == nil {
		return fmt.Errorf("precondition: soffice found on the seamed PATH at %s", p)
	}
	return s.buildTools(nil)
}

func (s *odlState) anOfficeToolRuns(ctx context.Context) error {
	if err := odlWriteDOCX(filepath.Join(s.ws, "a.docx")); err != nil {
		return err
	}
	_, s.convertErr = s.set.Convert(ctx, officetools.ConvertIn{Input: "a.docx", Format: "pdf", Output: "a.pdf"}, odlRun("v/text"))
	_, s.renderErr = s.set.Render(ctx, officetools.RenderIn{Input: "a.docx"}, odlRun("v/eyes"))
	return nil
}

func (s *odlState) itReturnsUnavailableNamingSoffice() error {
	for name, err := range map[string]error{officetools.ConvertName: s.convertErr, officetools.RenderName: s.renderErr} {
		if err == nil {
			return fmt.Errorf("%s succeeded without LibreOffice", name)
		}
		if k := herr.Kind(err); k != office.ReasonUnavailable {
			return fmt.Errorf("%s = %v (kind %s), want %s", name, err, k, office.ReasonUnavailable)
		}
		for _, want := range []string{"soffice", "LibreOffice was not found", "do not substitute another converter"} {
			if !strings.Contains(err.Error(), want) {
				return fmt.Errorf("%s refusal %q does not say %q", name, err, want)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(s.ws, "a.pdf")); !os.IsNotExist(err) {
		return fmt.Errorf("a refused office_convert wrote its output (stat: %v)", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.runs {
		if r.Argv != nil {
			return fmt.Errorf("a missing LibreOffice ran %v", r.Argv)
		}
	}
	return nil
}

func (s *odlState) statusMissingIsPublished() error {
	st, ok := s.lastStatus()
	if !ok {
		return errors.New("no office status was published")
	}
	if st.State != office.StateMissing {
		return fmt.Errorf("published %+v, want state %s", st, office.StateMissing)
	}
	if !strings.Contains(st.Reason, "soffice") {
		return fmt.Errorf("missing status reason %q does not name soffice", st.Reason)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Scenario: Fake soffice conversion handled (TC-23).
// ---------------------------------------------------------------------------

func (s *odlState) theFakeSoffice() error {
	if odlFakeSoffice == "" {
		return errors.New("service:fake-soffice was not built")
	}
	dir, err := s.tempDir()
	if err != nil {
		return err
	}
	s.record = filepath.Join(dir, "record")
	s.path = odlFakeSoffice
	fo := fakesoffice.Options{Noise: odlNoise, Record: s.record}
	if err := s.buildTools(fo.Env()); err != nil {
		return err
	}
	return nil
}

func (s *odlState) aDOCXIsConverted(ctx context.Context) error {
	if err := odlWriteDOCX(filepath.Join(s.ws, "source.docx")); err != nil {
		return err
	}
	out := filepath.Join("out", "result.pdf")
	text, err := s.set.Convert(ctx, officetools.ConvertIn{Input: "source.docx", Format: "pdf", Output: out}, odlRun("v/text"))
	if err != nil {
		return fmt.Errorf("office_convert = %v", err)
	}
	if !strings.Contains(text, "Engine: LibreOffice") {
		return fmt.Errorf("office_convert result %q does not name the engine", text)
	}
	s.convertOut = filepath.Join(s.ws, out)
	st, ok := s.lastStatus()
	if !ok || st.State != office.StateAvailable || st.Engine.Version != "24.2.0" || st.Engine.Path != odlFakeSoffice {
		return fmt.Errorf("published %+v, want the fake available at 24.2.0 (from --version)", st)
	}
	return nil
}

func (s *odlState) resultEqualsFakePDF() error {
	b, err := os.ReadFile(s.convertOut)
	if err != nil {
		return err
	}
	if string(b) != fakesoffice.PDF {
		return fmt.Errorf("result = %q, want the fake's PDF %q", b, fakesoffice.PDF)
	}
	return nil
}

func (s *odlState) processTreeGone(ctx context.Context) error {
	data, err := os.ReadFile(s.record)
	if err != nil {
		return fmt.Errorf("fake record: %w", err)
	}
	var pids []int
	converted := false
	for _, l := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		l = strings.TrimSpace(l)
		if rest, ok := strings.CutPrefix(l, "start "); ok {
			pid, err := strconv.Atoi(rest)
			if err != nil {
				return fmt.Errorf("bad record %q", l)
			}
			pids = append(pids, pid)
		}
		converted = converted || strings.HasPrefix(l, "convert ")
	}
	if len(pids) < 2 || !converted {
		return fmt.Errorf("the fake recorded %v; want a --version probe and a conversion", strings.Split(string(data), "\n"))
	}
	// The call has returned; the tree must already be awaited, so allow only
	// the OS's process-table settle time.
	wait, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for _, pid := range pids {
		if procwait.Poll(wait, func() bool { return !subprocesstest.Alive(pid) }) != nil {
			return fmt.Errorf("soffice %d outlived its call", pid)
		}
	}
	return nil
}

func (s *odlState) tailIsBounded() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var conv *soffice.Run
	for i := range s.runs {
		if strings.Contains(strings.Join(s.runs[i].Argv, " "), "--convert-to") {
			conv = &s.runs[i]
		}
	}
	if conv == nil {
		return fmt.Errorf("no conversion run was observed among %d runs", len(s.runs))
	}
	if conv.Err != nil || conv.ExitCode != 0 {
		return fmt.Errorf("conversion run exit %d, err %v", conv.ExitCode, conv.Err)
	}
	if conv.Written < odlNoise {
		return fmt.Errorf("the run printed %d bytes, want at least the fake's %d of noise", conv.Written, odlNoise)
	}
	if len(conv.Tail) == 0 || len(conv.Tail) > odlTailBytes {
		return fmt.Errorf("kept a tail of %d of %d bytes, want 1..%d", len(conv.Tail), conv.Written, odlTailBytes)
	}
	if !strings.Contains(strings.Join(conv.Argv, " "), "--headless --norestore --nolockcheck -env:UserInstallation=file://") {
		return fmt.Errorf("argv = %v, want a headless run with a private profile", conv.Argv)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Scenario: Office skills ship with the binary (golden).
// ---------------------------------------------------------------------------

func odlRepoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "src", "harness", "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("repository root (src/harness/go.mod) not found above the working directory")
		}
		dir = parent
	}
}

func (s *odlState) theBinarySkillProvider() error {
	c := cordis.New()
	s.closers = append(s.closers, c.Dispose)
	s.registry = skill.New(skill.Default(), nil)
	if _, err := s.registry.RegisterProvider(c, skilloffice.Provider{}, skilloffice.Options()); err != nil {
		return fmt.Errorf("register %s: %w", skilloffice.Name, err)
	}
	return nil
}

func (s *odlState) theCatalogueIsBuilt(ctx context.Context) error {
	cat, err := s.registry.Snapshot(ctx, skill.View{})
	if err != nil {
		return fmt.Errorf("snapshot: %w", err)
	}
	var b strings.Builder
	for _, e := range cat.Entries {
		d, err := s.registry.Load(ctx, skill.View{}, e.Name, skill.ByModel)
		if err != nil {
			return fmt.Errorf("load %s by the model: %w", e.Name, err)
		}
		if _, err := s.registry.Load(ctx, skill.View{}, e.Name, skill.ByUser); err != nil {
			return fmt.Errorf("load %s by the user: %w", e.Name, err)
		}
		fmt.Fprintf(&b, "== %s (%s, %s) %d bytes sha256:%s\ndescription: %s\nwhenToUse: %s\n\n%s\n",
			e.Name, e.Class, e.Provider, d.Body.Bytes, d.Body.Digest, e.Description, e.WhenToUse, d.Body.Text)
		s.entries = append(s.entries, e.Name)
	}
	s.catalog = b.String()
	return nil
}

func (s *odlState) skillsEqualGolden() error {
	want := []string{"office", "office-docx", "office-pptx", "office-xlsx"}
	if strings.Join(s.entries, ",") != strings.Join(want, ",") {
		return fmt.Errorf("listed %v, want %v", s.entries, want)
	}
	root, err := odlRepoRoot()
	if err != nil {
		return err
	}
	file := filepath.Join(root, "src", "harness", "internal", "context", "skill", "office", "testdata", "skill", "office.golden")
	b, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("committed golden: %w", err)
	}
	norm := func(x string) string { return strings.ReplaceAll(x, "\r\n", "\n") }
	if g, w := norm(s.catalog), norm(string(b)); g != w {
		return fmt.Errorf("catalogue differs from %s:\n%s", filepath.ToSlash(file), golden.Diff(w, g))
	}
	for _, name := range s.entries {
		if !strings.Contains(s.catalog, "== "+name+" (embedded, "+skilloffice.Name+")") {
			return fmt.Errorf("%s is not listed as embedded by %s", name, skilloffice.Name)
		}
	}
	return nil
}

var (
	odlRegisterH11 = regexp.MustCompile(`\{ID:\s*"H-11",\s*ClosingStep:\s*"36\.5"\}`)
	odlOpenH11     = regexp.MustCompile(`(?m)^\s*-\s*H-11\b`)
)

func (s *odlState) h11ClosedInRegister() error {
	root, err := odlRepoRoot()
	if err != nil {
		return err
	}
	reg, err := os.ReadFile(filepath.Join(root, "tools", "harness-gate", "closure", "obligations.go"))
	if err != nil {
		return fmt.Errorf("held-open register: %w", err)
	}
	if !odlRegisterH11.Match(reg) {
		return errors.New("the M4 held-open register does not close H-11 at step 36.5")
	}
	ev, err := os.ReadFile(filepath.Join(root, "docs", "stories", "harness-DSH-M4", "evidence", "DH-S-36.md"))
	if err != nil {
		return fmt.Errorf("DH-S-36 evidence record: %w", err)
	}
	text := strings.ReplaceAll(string(ev), "\r\n", "\n")
	_, items, ok := strings.Cut(text, "### Open items")
	if !ok {
		return errors.New("DH-S-36 evidence record has no open items section")
	}
	if !strings.Contains(items, "~~H-11~~: closed by 36.5") {
		return errors.New("DH-S-36 open items do not strike H-11 as closed by 36.5")
	}
	if odlOpenH11.MatchString(items) {
		return errors.New("DH-S-36 still lists H-11 as an open item")
	}
	return nil
}

// ---------------------------------------------------------------------------
// Registration and entrypoint.
// ---------------------------------------------------------------------------

func InitializeScenario_connectors_plugins_credentials_and_operations_office_documents_through_libreoffice(ctx *godog.ScenarioContext) {
	s := &odlState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = odlState{}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, _ error) (context.Context, error) {
		s.close()
		return c, nil
	})

	ctx.Step(`^no soffice on PATH$`, s.noSofficeOnPath)
	ctx.Step(`^an office tool runs$`, s.anOfficeToolRuns)
	ctx.Step(`^it returns unavailable naming soffice$`, s.itReturnsUnavailableNamingSoffice)
	ctx.Step(`^status missing is published$`, s.statusMissingIsPublished)

	ctx.Step(`^the fake soffice that answers --version and writes a fixed PDF$`, s.theFakeSoffice)
	ctx.Step(`^a DOCX is converted$`, s.aDOCXIsConverted)
	ctx.Step(`^the result file equals the fake's PDF$`, s.resultEqualsFakePDF)
	ctx.Step(`^the process tree is gone after the call$`, s.processTreeGone)
	ctx.Step(`^the tail is bounded$`, s.tailIsBounded)

	ctx.Step(`^the binary skill provider$`, s.theBinarySkillProvider)
	ctx.Step(`^the catalogue is built$`, s.theCatalogueIsBuilt)
	ctx.Step(`^the Office skills are listed with text equal to testdata/skill/office\.golden$`, s.skillsEqualGolden)
	ctx.Step(`^H-11 is closed in the register$`, s.h11ClosedInRegister)
}

func TestE2E_connectors_plugins_credentials_and_operations_office_documents_through_libreoffice(t *testing.T) {
	odlFakeSoffice = fakesoffice.Build(t)
	suite := godog.TestSuite{
		Name:                "connectors_plugins_credentials_and_operations_office_documents_through_libreoffice",
		ScenarioInitializer: InitializeScenario_connectors_plugins_credentials_and_operations_office_documents_through_libreoffice,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"connectors_plugins_credentials_and_operations_office_documents_through_libreoffice.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("office documents through LibreOffice scenarios failed")
	}
}
