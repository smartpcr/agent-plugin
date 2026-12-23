// Package openpath opens a registered workspace directory in an editor, a
// terminal or the file manager of the machine the host runs on (DH-D-HOST-9,
// DH-ADR-HOST-9). A request names a catalogue id and a directory, never a
// program: the catalogue finds each application, and Open starts it detached
// with the catalogue's own arguments and that directory (INV-M5-17). Only the
// owner opens, and only on a host that is local, was not started through SSH
// and has a display; elsewhere Eligible is false and no route is registered.
package openpath

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// The refusals of Open; after each of them nothing was started, except
// ReasonFailed, where the application ended with an error at once.
const (
	// ReasonOwnerLocal is a principal that is not the owner at the machine, or a
	// host that is not one to open windows on.
	ReasonOwnerLocal herr.Reason = "openpath/owner-local"
	// ReasonUnregistered is a path outside every registered workspace, or one
	// that is not an existing directory.
	ReasonUnregistered herr.Reason = "openpath/unregistered"
	// ReasonUnknownApp is an id the catalogue does not offer now.
	ReasonUnknownApp herr.Reason = "openpath/unknown-app"
	// ReasonPath is a directory whose name the application would misread.
	ReasonPath herr.Reason = "openpath/path-refused"
	// ReasonFailed is an application that did not start.
	ReasonFailed herr.Reason = "openpath/start-failed"
)

// Kind is an application's category, drawn as a glyph.
type Kind string

// The categories.
const (
	Editor      Kind = "editor"
	Terminal    Kind = "terminal"
	FileManager Kind = "file-manager"
)

// App is an application the catalogue offers.
type App struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Kind  Kind   `json:"kind"`
}

// Process is a started application, as far as Open looks at it.
type Process interface {
	Exited() <-chan struct{}
	ExitCode() int
}

// Service is host.openpath.
type Service interface {
	// Eligible reports whether this host opens windows at all.
	Eligible() bool
	// Apps is the applications the last look found on this machine. Once that
	// look is older than RefreshAfter, a new one starts in the background; only
	// the first look is waited for, until ctx ends.
	Apps(ctx context.Context) ([]App, error)
	// Locate is the registered workspace dir is in, and dir with its links
	// resolved; ReasonUnregistered when it is in none.
	Locate(ctx context.Context, dir string) (workspace.Workspace, string, error)
	// Workspace is the registered workspace id.
	Workspace(ctx context.Context, id string) (workspace.Workspace, error)
	// Open starts app on dir for who.
	Open(ctx context.Context, who access.Principal, app, dir string) error
}

// Options are what an Opener works with; a zero field is the real one.
type Options struct {
	Config Config
	// Local reports whether the listener serves this machine only.
	Local func() bool
	// Workspaces lists the registered workspaces.
	Workspaces func(ctx context.Context) ([]workspace.Workspace, error)
	// Catalogue replaces the built-in entries of GOOS.
	Catalogue []Entry
	GOOS      string
	Environ   []string
	Now       func() time.Time
	Start     func(ctx context.Context, spec subprocess.Spec) (Process, error)
	Run       func(ctx context.Context, spec subprocess.Spec, o subprocess.RunOptions) (subprocess.Result, error)
	// Lifetime ends a look that is still running.
	Lifetime context.Context
	Log      func(format string, args ...any)
}

// Opener is the Service.
type Opener struct {
	o   Options
	env subprocess.Env

	mu      sync.Mutex
	found   []located
	at      time.Time
	looked  bool
	looking chan struct{}
}

// New is an Opener over o.
func New(o Options) *Opener {
	o.Config = o.Config.withDefaults()
	if o.GOOS == "" {
		o.GOOS = runtime.GOOS
	}
	if o.Environ == nil {
		o.Environ = os.Environ()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Start == nil {
		o.Start = func(ctx context.Context, spec subprocess.Spec) (Process, error) { return subprocess.Start(ctx, spec) }
	}
	if o.Run == nil {
		o.Run = subprocess.Run
	}
	if o.Lifetime == nil {
		o.Lifetime = context.Background()
	}
	if o.Log == nil {
		o.Log = func(string, ...any) {}
	}
	if o.Catalogue == nil {
		o.Catalogue = catalogue(o.GOOS)
	}
	o.Catalogue = append(slices.Clone(o.Catalogue), o.Config.entries()...)
	return &Opener{o: o, env: appEnv(o.Environ)}
}

// Eligible is condition (2) of DH-ADR-HOST-9, as host/launch decides whether to
// open a browser (DH-LIB-OPEN-R5), with the listener's mode.
func (s *Opener) Eligible() bool {
	get := subprocess.Env(s.o.Environ).Get
	ssh := get("SSH_CONNECTION") != "" || get("SSH_CLIENT") != "" || get("SSH_TTY") != ""
	display := s.o.GOOS == "windows" || s.o.GOOS == "darwin" || get("DISPLAY") != "" || get("WAYLAND_DISPLAY") != ""
	return s.o.Config.enabled() && s.o.Local != nil && s.o.Local() && !ssh && display
}

// Apps implements Service.
func (s *Opener) Apps(ctx context.Context) ([]App, error) {
	found, err := s.look(ctx)
	apps := make([]App, 0, len(found))
	for _, l := range found {
		apps = append(apps, l.App)
	}
	return apps, err
}

// look is the applications the last look found; it starts a new look when that
// one is too old, and waits only when none has finished yet. One look runs at a
// time, under the service's lifetime, so a request that gives up does not end
// the look the others wait for.
func (s *Opener) look(ctx context.Context) ([]located, error) {
	if !s.Eligible() {
		return nil, herr.New(ReasonOwnerLocal, "this host opens no application")
	}
	s.mu.Lock()
	if s.looked && s.o.Now().Sub(s.at) < s.o.Config.RefreshAfter {
		defer s.mu.Unlock()
		return s.found, nil
	}
	done := s.looking
	if done == nil {
		done = make(chan struct{})
		s.looking = done
		go func() {
			found := s.locateAll(s.o.Lifetime)
			s.mu.Lock()
			s.found, s.at, s.looked, s.looking = found, s.o.Now(), true, nil
			s.mu.Unlock()
			close(done)
		}()
	}
	found, looked := s.found, s.looked
	s.mu.Unlock()
	if looked {
		return found, nil
	}
	var ended error
	select {
	case <-done:
	case <-ctx.Done():
		ended = context.Cause(ctx)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.looked {
		return s.found, nil
	}
	return nil, ended
}

// Locate implements Service.
func (s *Opener) Locate(ctx context.Context, dir string) (workspace.Workspace, string, error) {
	real, err := workspace.Resolve(dir)
	if err != nil || !filepath.IsAbs(dir) {
		return workspace.Workspace{}, "", herr.New(ReasonUnregistered, "the path is not an existing directory of a registered workspace")
	}
	var list []workspace.Workspace
	if s.o.Workspaces != nil {
		if list, err = s.o.Workspaces(ctx); err != nil {
			return workspace.Workspace{}, "", err
		}
	}
	best := -1
	for i, w := range list {
		root, err := workspace.Resolve(w.Path)
		if err == nil && inside(root, real) && (best < 0 || len(w.Path) > len(list[best].Path)) {
			best = i
		}
	}
	if best < 0 {
		return workspace.Workspace{}, "", herr.New(ReasonUnregistered, "the path is not an existing directory of a registered workspace")
	}
	return list[best], real, nil
}

func inside(root, dir string) bool {
	rel, err := filepath.Rel(root, dir)
	return err == nil && filepath.IsLocal(rel)
}

// Open implements Service.
func (s *Opener) Open(ctx context.Context, who access.Principal, app, dir string) error {
	if !who.IsOwner() || !s.Eligible() {
		return herr.New(ReasonOwnerLocal, "only the owner opens an application, at the machine the host runs on")
	}
	_, real, err := s.Locate(ctx, dir)
	if err != nil {
		return err
	}
	found, err := s.look(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(found, func(l located) bool { return l.ID == app })
	if i < 0 || !isProgram(found[i].argv[0]) {
		return herr.Newf(ReasonUnknownApp, "no application %q is offered on this machine", app)
	}
	l := found[i]
	if l.Refuse != "" && strings.ContainsAny(real, l.Refuse) {
		return herr.Newf(ReasonPath, "%s cannot be given a directory whose name has one of %q", l.Label, l.Refuse)
	}
	p, err := s.o.Start(ctx, subprocess.Spec{Argv: l.with(real), Env: s.env, Detach: true,
		Launch: sandbox.Trusted("a catalogued application of the owner's desktop, given only a registered workspace directory")})
	if err != nil {
		return herr.Wrap(ReasonFailed, err, "start "+l.Label)
	}
	return s.watch(ctx, l, p)
}

// watch waits LaunchWatch for an application that fails at once. One that is
// still running, or handed over to a running instance and ended well, opened.
func (s *Opener) watch(ctx context.Context, l located, p Process) error {
	t := time.NewTimer(s.o.Config.LaunchWatch)
	defer t.Stop()
	select {
	case <-p.Exited():
		if code := p.ExitCode(); code != 0 && !l.AnyExit {
			return herr.Newf(ReasonFailed, "%s ended at once with exit code %d", l.Label, code)
		}
	case <-t.C:
	case <-ctx.Done():
	}
	return nil
}

// appVars are the only variables an application inherits: what a desktop session
// needs to start one. No DSH_* variable and no credential is among them.
var appVars = []string{
	"PATH", "HOME", "USER", "LOGNAME", "SHELL", "LANG", "LC_ALL",
	"DISPLAY", "WAYLAND_DISPLAY", "XAUTHORITY", "XDG_RUNTIME_DIR", "XDG_CURRENT_DESKTOP", "XDG_SESSION_TYPE",
	"XDG_DATA_DIRS", "XDG_DATA_HOME", "XDG_CONFIG_DIRS", "XDG_CONFIG_HOME", "DBUS_SESSION_BUS_ADDRESS",
	"SYSTEMROOT", "SYSTEMDRIVE", "WINDIR", "COMSPEC", "PATHEXT", "PROGRAMFILES", "PROGRAMFILES(X86)", "PROGRAMDATA",
	"USERNAME", "USERPROFILE", "HOMEDRIVE", "HOMEPATH", "APPDATA", "LOCALAPPDATA", "TEMP", "TMP", "TMPDIR",
}

func appEnv(host []string) subprocess.Env {
	var env subprocess.Env
	for _, kv := range host {
		name, _, ok := strings.Cut(kv, "=")
		if ok && slices.ContainsFunc(appVars, func(v string) bool { return strings.EqualFold(v, name) }) {
			env = append(env, kv)
		}
	}
	return env
}

// Workspace implements Service.
func (s *Opener) Workspace(ctx context.Context, id string) (workspace.Workspace, error) {
	if s.o.Workspaces != nil {
		list, err := s.o.Workspaces(ctx)
		if err != nil {
			return workspace.Workspace{}, err
		}
		if i := slices.IndexFunc(list, func(w workspace.Workspace) bool { return w.ID == id }); i >= 0 {
			return list[i], nil
		}
	}
	return workspace.Workspace{}, herr.Newf(ReasonUnregistered, "no workspace %q", id)
}
