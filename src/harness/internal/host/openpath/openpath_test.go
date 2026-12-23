package openpath

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

var bg = context.Background()

// proc is an application that ended with code, or still runs when code is -1.
type proc struct{ code int }

func (p proc) Exited() <-chan struct{} {
	c := make(chan struct{})
	if p.code >= 0 {
		close(c)
	}
	return c
}
func (p proc) ExitCode() int { return p.code }

// machine is a fake desktop: a workspace W, a file as each program, and a
// starter and a runner that record.
type machine struct {
	t       *testing.T
	o       Options
	w       string
	exe     string
	now     time.Time
	exit    int
	mu      sync.Mutex
	started []subprocess.Spec
	ran     [][]string
	answer  func(argv []string) (string, error)
}

func newMachine(t *testing.T) *machine {
	t.Helper()
	real, err := workspace.Resolve(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m := &machine{t: t, w: filepath.Join(real, "w"), exe: filepath.Join(real, "editor.exe"), now: time.Unix(1000, 0), exit: -1}
	if err := os.MkdirAll(filepath.Join(m.w, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	m.write(m.exe, "")
	m.o = Options{
		Config: Config{LaunchWatch: time.Millisecond},
		Local:  func() bool { return true },
		GOOS:   "linux", Environ: []string{"DISPLAY=:0", "HOME=" + real, "PATH=" + real, "DSH_TOKEN=secret", "ANTHROPIC_API_KEY=secret"},
		Catalogue: []Entry{{App: App{"editor", "Editor", Editor}, Files: []string{m.exe}}},
		Workspaces: func(context.Context) ([]workspace.Workspace, error) {
			return []workspace.Workspace{{ID: "w1", Path: m.w}}, nil
		},
		Now: func() time.Time { return m.now },
		Start: func(_ context.Context, s subprocess.Spec) (Process, error) {
			m.started = append(m.started, s)
			return proc{m.exit}, nil
		},
		Run: func(_ context.Context, s subprocess.Spec, ro subprocess.RunOptions) (subprocess.Result, error) {
			m.mu.Lock()
			defer m.mu.Unlock()
			if ro.Timeout <= 0 || ro.MaxOutput <= 0 {
				t.Errorf("probe %q has no bound: %+v", s.Argv, ro)
			}
			m.ran = append(m.ran, s.Argv)
			out, err := m.answer(s.Argv)
			return subprocess.Result{Started: true, Stdout: subprocess.Output{Bytes: []byte(out)}}, err
		},
	}
	return m
}

func (m *machine) write(p, text string) {
	m.t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		m.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o755); err != nil {
		m.t.Fatal(err)
	}
}

func (m *machine) ids(s *Opener) []string {
	m.t.Helper()
	apps, err := s.Apps(bg)
	if err != nil {
		m.t.Fatal(err)
	}
	ids := []string{}
	for _, a := range apps {
		ids = append(ids, a.ID)
	}
	return ids
}

// settle waits for the look that runs in the background, if any.
func settle(s *Opener) {
	s.mu.Lock()
	done := s.looking
	s.mu.Unlock()
	if done != nil {
		<-done
	}
}

// The owner's open starts the locator with the workspace directory and nothing
// else: detached, on the null device, with no variable the host keeps private.
func TestOpenStartsDetachedWithOnlyCatalogueArguments(t *testing.T) {
	m := newMachine(t)
	if err := New(m.o).Open(bg, access.OwnerPrincipal(), "editor", m.w); err != nil {
		t.Fatal(err)
	}
	if len(m.started) != 1 {
		t.Fatalf("%d starts", len(m.started))
	}
	s := m.started[0]
	if !s.Detach || !slices.Equal(s.Argv, []string{m.exe, m.w}) || s.Stdin != nil || s.Stdout != nil || s.Stderr != nil {
		t.Errorf("Detach=%v argv=%q streams=%v,%v,%v", s.Detach, s.Argv, s.Stdin, s.Stdout, s.Stderr)
	}
	if e := strings.Join(s.Env, "\n"); strings.Contains(e, "secret") || !strings.Contains(e, "DISPLAY=:0") {
		t.Errorf("environment %q", e)
	}
	if reflect.DeepEqual(s.Launch, subprocess.Spec{}.Launch) {
		t.Error("no launch plan")
	}
}

// What Open returns from the real starter is owned by no Registry.
func TestStartedApplicationHasNoRegistryEntry(t *testing.T) {
	m := newMachine(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	m.o.Catalogue = []Entry{{App: App{"editor", "Editor", Editor}, Files: []string{self}, Args: []string{"-test.run=^$"}}}
	var p *subprocess.Process
	m.o.Start = func(ctx context.Context, s subprocess.Spec) (Process, error) {
		var err error
		p, err = subprocess.Start(ctx, s)
		return p, err
	}
	if err := New(m.o).Open(bg, access.OwnerPrincipal(), "editor", m.w); err != nil {
		t.Fatal(err)
	}
	if !p.Detached() || p.Owner().Kind != subprocess.Detached {
		t.Errorf("owner %+v", p.Owner())
	}
	<-p.Exited()
}

func TestOpenRefusalsStartNothing(t *testing.T) {
	m := newMachine(t)
	outside := filepath.Dir(m.w)
	file := filepath.Join(m.w, "a.txt")
	m.write(file, "x")
	owner := access.OwnerPrincipal()
	for name, c := range map[string]struct {
		who      access.Principal
		app, dir string
		want     herr.Reason
	}{
		"outside every workspace": {owner, "editor", outside, ReasonUnregistered},
		"a file":                  {owner, "editor", file, ReasonUnregistered},
		"missing":                 {owner, "editor", filepath.Join(m.w, "none"), ReasonUnregistered},
		"relative":                {owner, "editor", ".", ReasonUnregistered},
		"climbing out":            {owner, "editor", m.w + string(filepath.Separator) + "..", ReasonUnregistered},
		"unknown application":     {owner, m.exe, m.w, ReasonUnknownApp},
		"a LAN principal":         {access.Principal{Kind: "lan", ID: "p"}, "editor", m.w, ReasonOwnerLocal},
		"a viewer":                {access.Principal{Kind: "viewer", ID: "v"}, "editor", m.w, ReasonOwnerLocal},
	} {
		if err := New(m.o).Open(bg, c.who, c.app, c.dir); !herr.Has(err, c.want) {
			t.Errorf("%s: %v, want %s", name, err, c.want)
		}
	}
	if len(m.started) != 0 {
		t.Errorf("started %v", m.started)
	}
}

func TestOnlyALocalHostWithADisplayIsEligible(t *testing.T) {
	off := false
	for name, change := range map[string]func(*Options){
		"remote mode": func(o *Options) { o.Local = func() bool { return false } },
		"SSH":         func(o *Options) { o.Environ = append(o.Environ, "SSH_CONNECTION=1 2 3 4") },
		"no display":  func(o *Options) { o.Environ = o.Environ[1:] },
		"turned off":  func(o *Options) { o.Config.Enabled = &off },
	} {
		m := newMachine(t)
		change(&m.o)
		s := New(m.o)
		if s.Eligible() {
			t.Errorf("%s: eligible", name)
		}
		if err := s.Open(bg, access.OwnerPrincipal(), "editor", m.w); !herr.Has(err, ReasonOwnerLocal) || len(m.started) != 0 {
			t.Errorf("%s: %v, %d starts", name, err, len(m.started))
		}
	}
	m := newMachine(t)
	m.o.GOOS, m.o.Environ = "windows", nil
	if !New(m.o).Eligible() {
		t.Error("windows needs no DISPLAY")
	}
}

// Only a file this system runs is offered, and one that stops being such a file
// after the look is refused at the open.
func TestOnlyAProgramIsALauncher(t *testing.T) {
	m := newMachine(t)
	dir := filepath.Dir(m.w)
	notes := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(notes, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(dir, "folder.exe")
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	batch := filepath.Join(dir, "batch.cmd")
	if err := os.WriteFile(batch, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	bad := []string{notes, folder, batch, os.DevNull}
	if runtime.GOOS != "windows" {
		sock := filepath.Join(dir, "s")
		l, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = l.Close() })
		bad = append(bad, sock)
	}
	for _, p := range bad {
		m.o.Catalogue = []Entry{{App: App{"bad", "Bad", Editor}, Files: []string{p}}}
		m.o.Config.Apps = []AppConfig{{ID: "mine", Command: []string{p}}}
		s := New(m.o)
		if got := m.ids(s); len(got) != 0 {
			t.Errorf("%s: offered %v", p, got)
		}
		for _, app := range []string{"bad", "mine"} {
			if err := s.Open(bg, access.OwnerPrincipal(), app, m.w); !herr.Has(err, ReasonUnknownApp) {
				t.Errorf("%s: open %s: %v", p, app, err)
			}
		}
	}

	m.o.Catalogue, m.o.Config.Apps = []Entry{{App: App{"editor", "Editor", Editor}, Files: []string{m.exe}}}, nil
	s := New(m.o)
	if got := m.ids(s); !slices.Equal(got, []string{"editor"}) {
		t.Fatalf("offered %v", got)
	}
	if err := os.Remove(m.exe); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(m.exe, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := s.Open(bg, access.OwnerPrincipal(), "editor", m.w); !herr.Has(err, ReasonUnknownApp) {
		t.Errorf("a launcher that became a directory: %v", err)
	}
	if len(m.started) != 0 {
		t.Errorf("started %v", m.started)
	}
}

// The found applications are kept for RefreshAfter; a launcher that is gone is
// refused at once and dropped by the look that the first request after it starts.
func TestCatalogueIsRefreshed(t *testing.T) {
	m := newMachine(t)
	later := filepath.Join(filepath.Dir(m.w), "later.exe")
	m.o.Catalogue = append(m.o.Catalogue, Entry{App: App{"later", "Later", Terminal}, Files: []string{later}})
	s := New(m.o)
	if got := m.ids(s); !slices.Equal(got, []string{"editor"}) {
		t.Fatalf("first look %v", got)
	}
	m.write(later, "")
	if err := os.Remove(m.exe); err != nil {
		t.Fatal(err)
	}
	m.now = m.now.Add(59 * time.Second)
	if got := m.ids(s); !slices.Equal(got, []string{"editor"}) {
		t.Errorf("before RefreshAfter %v", got)
	}
	if err := s.Open(bg, access.OwnerPrincipal(), "editor", m.w); !herr.Has(err, ReasonUnknownApp) {
		t.Errorf("a removed launcher: %v", err)
	}
	m.now = m.now.Add(2 * time.Second)
	m.ids(s)
	settle(s)
	if got := m.ids(s); !slices.Equal(got, []string{"later"}) {
		t.Errorf("after RefreshAfter %v", got)
	}
}

// Once a list exists, a slow probe delays no request, and the requests that
// come meanwhile start no second look.
func TestStaleCatalogueDoesNotWaitForANewLook(t *testing.T) {
	m := newMachine(t)
	m.o.Catalogue = append(m.o.Catalogue, Entry{App: App{"b", "B", Editor}, Bundle: "x"})
	m.answer = func([]string) (string, error) { return "", nil }
	s := New(m.o)
	if got := m.ids(s); !slices.Equal(got, []string{"editor"}) {
		t.Fatalf("first look %v", got)
	}
	first := len(m.ran)
	if first == 0 {
		t.Fatal("the first look ran no probe")
	}
	hold := make(chan struct{})
	m.answer = func([]string) (string, error) { <-hold; return "", nil }
	m.now = m.now.Add(2 * time.Minute)
	ctx, cancel := context.WithTimeout(bg, 5*time.Second)
	defer cancel()
	for range 3 {
		apps, err := s.Apps(ctx)
		if err != nil || len(apps) != 1 || apps[0].ID != "editor" {
			t.Errorf("during a look %v, %v", apps, err)
		}
	}
	if ctx.Err() != nil {
		t.Error("Apps waited for the held probe")
	}
	close(hold)
	settle(s)
	if got := len(m.ran); got != 2*first {
		t.Errorf("%d probes after two looks, want %d", got, 2*first)
	}
}

func TestOperatorEntryIsOffered(t *testing.T) {
	m := newMachine(t)
	m.o.Catalogue = []Entry{}
	m.o.Config.Apps = []AppConfig{{ID: "mine", Command: []string{m.exe, "--dir", PathArg, "--new"}}, {ID: "gone", Command: []string{m.exe + ".none"}}}
	s := New(m.o)
	if got := m.ids(s); !slices.Equal(got, []string{"mine"}) {
		t.Fatalf("offered %v", got)
	}
	sub := filepath.Join(m.w, "sub")
	if err := s.Open(bg, access.OwnerPrincipal(), "mine", sub); err != nil {
		t.Fatal(err)
	}
	if got := m.started[0].Argv; !slices.Equal(got, []string{m.exe, "--dir", sub, "--new"}) {
		t.Errorf("argv %q", got)
	}
}

func TestOpenReportsAnApplicationThatFailsAtOnce(t *testing.T) {
	m := newMachine(t)
	m.exit, m.o.Config.LaunchWatch = 3, time.Minute
	if err := New(m.o).Open(bg, access.OwnerPrincipal(), "editor", m.w); !herr.Has(err, ReasonFailed) {
		t.Errorf("exit 3: %v", err)
	}
	m.o.Catalogue[0].AnyExit = true
	if err := New(m.o).Open(bg, access.OwnerPrincipal(), "editor", m.w); err != nil {
		t.Errorf("an exit code that says nothing: %v", err)
	}
}

// Windows Terminal would run what follows a ";" in a directory's name.
func TestDirectoryTheApplicationWouldMisreadIsRefused(t *testing.T) {
	m := newMachine(t)
	dir := filepath.Join(m.w, "a;calc")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	m.o.Catalogue[0].Refuse = ";"
	if err := New(m.o).Open(bg, access.OwnerPrincipal(), "editor", dir); !herr.Has(err, ReasonPath) || len(m.started) != 0 {
		t.Errorf("%v, %d starts", err, len(m.started))
	}
	for _, e := range catalogue("windows") {
		if e.ID == "windows-terminal" && !strings.Contains(e.Refuse, ";") {
			t.Error("the Windows Terminal entry accepts ;")
		}
	}
}

func plist(id string) string {
	return `<?xml version="1.0"?><plist version="1.0"><dict><key>CFBundleName</key><string>X</string><key>CFBundleIdentifier</key><string>` + id + `</string></dict></plist>`
}

// Spotlight finds an application outside the usual places; a bundle with another
// identifier is passed over, and a query past its deadline offers nothing.
func TestSpotlightFindsAMovedApplication(t *testing.T) {
	m := newMachine(t)
	root := filepath.Dir(m.w)
	other, moved := filepath.Join(root, "Other.app"), filepath.Join(root, "Moved.app")
	m.write(filepath.Join(other, "Contents", "Info.plist"), plist("com.example.other"))
	m.write(filepath.Join(moved, "Contents", "Info.plist"), plist("com.example.app"))
	m.o.GOOS = "darwin"
	m.o.Catalogue = []Entry{{App: App{"app", "App", Editor}, Bundle: "com.example.app", Bundles: []string{filepath.Join(root, "Usual.app"), other}}}
	m.answer = func(argv []string) (string, error) {
		if argv[0] == "/usr/bin/mdfind" {
			if argv[1] != "kMDItemCFBundleIdentifier == 'com.example.app'" {
				t.Errorf("query %q", argv)
			}
			return other + "\n" + moved + "\n", nil
		}
		b, err := os.ReadFile(argv[len(argv)-1])
		return string(b), err
	}
	s := New(m.o)
	if got := m.ids(s); !slices.Equal(got, []string{"app"}) {
		t.Fatalf("found %v", got)
	}
	if got := s.found[0].with(m.w); !slices.Equal(got, []string{"/usr/bin/open", "-a", moved, m.w}) {
		t.Errorf("argv %q", got)
	}
	m.answer = func([]string) (string, error) { return "", herr.New(subprocess.ReasonDeadline, "deadline") }
	if got := m.ids(New(m.o)); len(got) != 0 {
		t.Errorf("a query past its deadline offers %v", got)
	}
}

func TestWindowsAppPathsAndDesktopEntries(t *testing.T) {
	m := newMachine(t)
	root := filepath.Dir(m.w)
	m.o.Environ = append(m.o.Environ, "SYSTEMROOT="+root, "XDG_DATA_HOME="+root)
	m.o.Catalogue = []Entry{
		{App: App{"reg", "Reg", Editor}, AppPath: "editor.exe"},
		{App: App{"other", "Other", Editor}, AppPath: "other.exe"},
		{App: App{"desk", "Desk", Editor}, Desktop: "desk"},
	}
	m.answer = func(argv []string) (string, error) {
		if !strings.HasPrefix(argv[2], "HKLM") {
			return "", nil
		}
		return "\r\nHKEY_LOCAL_MACHINE\\...\r\n    (Default)    REG_SZ    " + m.exe + "\r\n", nil
	}
	m.write(filepath.Join(root, "applications", "desk.desktop"), "[Desktop Entry]\nName=Desk\nExec="+execQuote(m.exe)+" %F\n[Desktop Action new]\nExec=/none\n")
	if got := m.ids(New(m.o)); !slices.Equal(got, []string{"reg", "desk"}) {
		t.Errorf("found %v", got)
	}
}

// execQuote is p as a quoted argument of Exec, escaped once for the quotes and
// once for the string value.
func execQuote(p string) string {
	return `"` + strings.ReplaceAll(p, `\`, `\\\\`) + `"`
}

// A desktop entry is started with its own arguments, so a wrapped application
// opens; one whose Exec cannot be read is not offered.
func TestDesktopEntryKeepsItsArguments(t *testing.T) {
	for exec, want := range map[string][]string{
		"EXE":                  {},
		"EXE run --flag id %F": {"run", "--flag", "id"},
		"EXE run --file-forwarding dev.zed.Zed @@u %U @@": {"run", "--file-forwarding", "dev.zed.Zed"},
		"editor.exe VAR=x app %i %F":                      {"VAR=x", "app"},
		"EXE %F --no-sandbox":                             {"--no-sandbox"},
		`EXE "a b" "" 100%% "\\$x\\\\" 'c d'`:             {"a b", "", "100%", `$x\`, "c d"},
		`EXE "open %F`:                                    nil,
		"EXE --file=%f":                                   nil,
		"%F":                                              nil,
		"":                                                nil,
	} {
		m := newMachine(t)
		root := filepath.Dir(m.w)
		m.o.Environ = append(m.o.Environ, "XDG_DATA_HOME="+root)
		m.o.Catalogue = []Entry{{App: App{"desk", "Desk", Editor}, Desktop: "desk"}}
		m.write(filepath.Join(root, "applications", "desk.desktop"), "[Desktop Entry]\nExec="+strings.Replace(exec, "EXE", execQuote(m.exe), 1)+"\n")
		err := New(m.o).Open(bg, access.OwnerPrincipal(), "desk", m.w)
		if want == nil {
			if !herr.Has(err, ReasonUnknownApp) || len(m.started) != 0 {
				t.Errorf("Exec=%s: %v, %d starts", exec, err, len(m.started))
			}
			continue
		}
		if err != nil || len(m.started) != 1 {
			t.Errorf("Exec=%s: %v, %d starts", exec, err, len(m.started))
			continue
		}
		if got, want := m.started[0].Argv, slices.Concat([]string{m.exe}, want, []string{m.w}); !slices.Equal(got, want) {
			t.Errorf("Exec=%s: argv %q, want %q", exec, got, want)
		}
	}
}

// A request that gives up does not wait for a slow look, nor end it.
func TestAppsReturnsWhenTheRequestEnds(t *testing.T) {
	m := newMachine(t)
	hold := make(chan struct{})
	m.o.Catalogue = []Entry{{App: App{"b", "B", Editor}, Bundle: "x"}, m.o.Catalogue[0]}
	m.answer = func([]string) (string, error) { <-hold; return "", nil }
	s := New(m.o)
	ctx, cancel := context.WithCancel(bg)
	cancel()
	if apps, err := s.Apps(ctx); err == nil || len(apps) != 0 {
		t.Errorf("%v, %v", apps, err)
	}
	close(hold)
	if got := m.ids(s); !slices.Equal(got, []string{"editor"}) {
		t.Errorf("found %v", got)
	}
}
