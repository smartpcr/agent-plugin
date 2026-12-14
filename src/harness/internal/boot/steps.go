package boot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/expr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/headless"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/diag"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/inspect"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/inventory"
	hostlaunch "github.com/smartpcr/agent-plugin/src/harness/internal/host/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/replay"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/fsx"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// Real are the steps of a real launch.
type Real struct{}

var _ Steps = Real{}

// Facts builds the launch facts from the request. The operating system's proxy
// setting is read here once, bounded, and frozen as the launch source "system",
// below every other source (DH-D-UTIL-9); a request that carries one keeps it.
func (Real) Facts(_ context.Context, s *State) error {
	req := s.Options.Request
	if req.SystemProxy == nil {
		read := s.Options.SystemProxy
		if read == nil {
			read = egress.ReadSystemProxy
		}
		req.SystemProxy, s.SystemProxy = egress.SystemProxyEnv(read)
	}
	d, env, err := launch.Build(req)
	if err != nil {
		return err
	}
	s.Data, s.Env = d, env
	return nil
}

// Home creates the home's directories if needed and checks they are private.
func (Real) Home(_ context.Context, s *State) error {
	s.Home = home.New(s.Data.Home)
	return home.Ensure(s.Home)
}

// Guards installs the fatal path: the log ring, the report writer and the crash
// output of the runtime. The watchdog is the tree's status hook (step 5).
func (Real) Guards(_ context.Context, s *State) error {
	s.Ring = diag.NewRing(diag.RingSize)
	// With a store, every name it reports (a named reference such as GITHUB_PAT
	// included) is masked, and so is every value it releases later; without one,
	// the credential shapes are the fallback.
	isSecret := secret.SecretShaped
	var masker diag.Masker
	if store := s.Options.Secrets; store != nil {
		isSecret, masker = store.IsSecretName, store
	}
	var secrets []string
	if s.Env != nil {
		for _, name := range s.Env.Names() {
			if isSecret(name) {
				if v, _, ok := s.Env.Lookup(name); ok {
					secrets = append(secrets, v)
				}
			}
		}
	}
	s.Diag = diag.New(diag.Config{
		Reports: s.Home.Reports(),
		Stderr:  s.Stderr,
		Facts:   diag.Facts{Version: s.Data.Version, OS: s.Data.OS, Profile: s.Data.Profile},
		Ring:    s.Ring,
		Secrets: secrets,
		Masker:  masker,
		Now:     s.Clock.Now,
		// A fatal error during the run stops the app; Run then unloads within
		// FatalReleaseTimeout.
		Release:        func(context.Context) { s.App.Stop(launch.Fatal, output.Fatal) },
		ReleaseTimeout: s.limits().FatalReleaseTimeout,
	})
	uninstall, err := diag.Install(s.Home.Run())
	if err != nil {
		// The crash file is a convenience; the fatal path stands without it.
		_, _ = fmt.Fprintf(s.Ring, "boot: crash output not installed: %v\n", err)
	}
	s.OnRelease(uninstall)
	printSystemProxy(s)
	return nil
}

// printSystemProxy writes each diagnostic of the system proxy read in step 1 (an
// unsupported PAC address, a failed or slow reader, a value that is not a proxy
// address) once to the diagnostic stream, where the launch prints it before any
// entry loads (DH-ADR-UTIL-10), and to the ring for a later report.
func printSystemProxy(s *State) {
	for _, d := range s.SystemProxy {
		line := "dsh: proxy: " + d.String() + "\n"
		if s.Stderr != nil {
			_, _ = io.WriteString(s.Stderr, line)
		}
		if s.Ring != nil {
			_, _ = io.WriteString(s.Ring, line)
		}
	}
}

// Layers reads and parses every layer of the profile, keeping the bytes read as
// the reload's baseline, and builds the launcher layer: with --safe it disables the
// plugins group and the optional bundles (DH-ADR-BOOT-12), and web's --bind and
// --port merge into host.listen.
func (Real) Layers(_ context.Context, s *State) error {
	files := map[string][]byte{}
	read := layerReader(s.Options.Request.ReadFile)
	launcher, err := launcherOps(s.Options.Profile, s.Data)
	if err != nil {
		return err
	}
	layers, issues, err := profile.Stack(s.Options.Profile, profile.Sources{
		Home:     s.Data.Home,
		Overlays: s.Data.Overlays,
		Safe:     s.Data.Safe,
		Launcher: launcher,
		Read: func(path string) ([]byte, error) {
			data, err := read(path)
			switch {
			case err == nil:
				files[path] = data
			case errors.Is(err, fs.ErrNotExist):
				files[path] = nil
			}
			return data, err
		},
	})
	if err != nil {
		return err
	}
	s.Layers, s.Issues, s.layerFiles = layers, issues, files
	return nil
}

// layerReader is the request's file read, or fsx.ReadFile: a layer is read while
// the running harness edits it, so not with os.ReadFile, which on Windows holds
// the file against the rename that publishes the edit (config.Service).
func layerReader(read launch.ReadFile) config.ReadFile {
	if read == nil {
		return fsx.ReadFile
	}
	return config.ReadFile(read)
}

// Compose composes the layers into the tree to apply (pure).
func (Real) Compose(_ context.Context, s *State) error {
	composed, index, issues := loader.Compose(s.Layers)
	s.Composed, s.Index = composed, index
	s.Issues = append(s.Issues, issues...)
	for _, issue := range s.Issues {
		_, _ = fmt.Fprintf(s.Ring, "boot: layer issue: %s\n", issue.Error())
	}
	return nil
}

// Tree creates the tree without the console exporter, provides the launch
// services and mounts the loader with the catalogue and the evaluator.
func (Real) Tree(ctx context.Context, s *State) error {
	cat := s.Options.Catalog
	if cat == nil {
		var err error
		if cat, err = builtin.Catalog(); err != nil {
			return err
		}
	}
	opts := launch.Scope(s.Data, s.Env, secret.SecretShaped)
	opts.Views = cat.Views()
	ev, err := expr.New(opts)
	if err != nil {
		return err
	}
	var exporters []cordis.Exporter
	if s.Ring != nil {
		exporters = append(exporters, s.Ring)
	}
	var log func(string)
	if s.Ring != nil {
		log = func(line string) { _, _ = s.Ring.Write([]byte(line)) }
	}
	t := newTree(log, s.limits().CleanupWarnAfter, cordis.WithExporters(exporters...))
	root := t.root
	procs := openProcesses(ctx, s)
	t.procs = procs
	// Every tree started while the tree is live is the host's: the shell tools,
	// plugin hosts, MCP servers and workflows start theirs without adding them,
	// so the registry adopts them (Live for the work summary, StopAll for the
	// forced stop, PeerTree, the owner record), until Unload.
	t.unadopt = procs.Adopt()
	s.Host = t
	if s.Diag != nil {
		if _, err := diag.Key.Provide(root, s.Diag); err != nil {
			return err
		}
	}
	if _, err := launch.AppKey.Provide(root, launch.App(s.App)); err != nil {
		return err
	}
	if _, err := launch.DataKey.Provide(root, s.Data.Clone()); err != nil {
		return err
	}
	if _, err := launch.ProcessesKey.Provide(root, procs); err != nil {
		return err
	}
	// The launch's sharing gate and the trusted launch lookup egress reads proxy
	// names through: both on the root, before any entry loads.
	if s.Sharing == nil {
		s.Sharing = sharing.New(sharing.Config{}, s.Env.Func())
	}
	if _, err := sharing.Key.Provide(root, s.Sharing); err != nil {
		return err
	}
	if _, err := egress.LaunchKey.Provide(root, egress.Lookup(s.Env.Trusted().Func())); err != nil {
		return err
	}
	if _, err := secret.LaunchKey.Provide(root, secret.Lookup(s.Env.Func())); err != nil {
		return err
	}
	// The launch's home (session.store opens its database there) and what
	// agent.presets resolves its declarations' children in: this tree's catalogue
	// and evaluator.
	if _, err := home.Key.Provide(root, s.Home); err != nil {
		return err
	}
	if _, err := agentpreset.HostKey.Provide(root, agentpreset.Host{Catalogue: cat, Evaluator: ev, Version: s.Data.Version}); err != nil {
		return err
	}
	if o := s.Options.Stdio; o != nil {
		if _, err := launch.StdioKey.Provide(root, *o); err != nil {
			return err
		}
	}
	// The layer that supplied each composed entry, which host.inventory names as
	// its bundle; it follows every reload (layerOwner).
	if _, err := inventory.LayersKey.Provide(root, s.layerOwner); err != nil {
		return err
	}
	// What host.inspect's Runtime and Config providers read: the version and each
	// catalogue component's config type (a shape, never a value).
	if _, err := inspect.HostKey.Provide(root, inspect.Host{Version: s.Data.Version, Config: func(name string) (reflect.Type, bool) {
		item, err := cat.Lookup(name)
		return item.Config, err == nil
	}}); err != nil {
		return err
	}
	fiber, err := root.Use(loader.Component, loader.Options{Resolver: cat, Evaluator: ev})
	if err != nil {
		return err
	}
	if err := fiber.Wait(); err != nil {
		return err
	}
	svc, err := loader.Key.Get(root)
	if err != nil {
		return err
	}
	t.svc.Store(svc)
	s.Service = svc
	s.catalog, s.evaluator, s.root = cat, ev, root
	return nil
}

// Settle applies the composition and waits until no entry is loading, at most
// StartupTimeout on the clock; a stop asked meanwhile ends the wait.
func (Real) Settle(ctx context.Context, s *State) error {
	if s.Service == nil {
		return errors.New("no loader")
	}
	done := make(chan error, 1)
	go func() { done <- s.Service.Apply(s.Composed) }()
	select {
	case err := <-done:
		s.ApplyErr = err
		if err != nil {
			_, _ = fmt.Fprintf(s.Ring, "boot: apply: %v\n", err)
		}
	case <-s.Clock.After(s.limits().StartupTimeout):
		_, _ = fmt.Fprintf(s.Ring, "boot: entries still loading after %s\n", s.limits().StartupTimeout)
	case <-s.App.Stopping():
		_, _ = fmt.Fprintln(s.Ring, "boot: stop requested during start-up")
	case <-ctx.Done():
	}
	return nil
}

// PolicyComponents are the components whose enabled entries are required in every
// profile: the outbound policy (proxy names and certificate authorities) and the
// sharing settings. One that fails to initialize stops the launch before ready.
var PolicyComponents = []string{egress.Name, sharing.Name}

// Audit checks the required entries (the profile's and every enabled entry of a
// PolicyComponents component) and lists every outbound kind as the launch's
// gate decides it: the gate Tree provided, configured by the host.sharing entry
// of the composed layers (every kind off without one), with DSH_SHARING_OFF read
// from the launch environment.
func (Real) Audit(_ context.Context, s *State) error {
	if s.Sharing == nil {
		s.Sharing = sharing.New(sharing.Config{}, s.Env.Func())
	}
	s.Audit.FromGate(s.Sharing)
	if s.Service == nil {
		return errors.New("no loader")
	}
	inactive, err := audit(s.Service, s.Options.Profile.Required, PolicyComponents...)
	s.Audit.Inactive = inactive
	return err
}

// openProcesses is the process provider's start (DH-D-EXEC-2, 19.4.1, 19.4.2):
// the tree owner is chosen once, on Linux after asking the user service manager
// for a delegated scope when the host's own control group is not writable, and
// a weaker rung is logged once; the owner record in the home's run directory is
// read, and what a crashed host left running is logged, never stopped.
func openProcesses(ctx context.Context, s *State) *subprocess.Registry {
	logf := func(format string, args ...any) {
		if s.Ring != nil {
			_, _ = fmt.Fprintf(s.Ring, format, args...)
		}
	}
	runDir := ""
	if s.Home.Root() != "" {
		runDir = s.Home.Run()
	}
	procs, leftovers, err := subprocess.OpenRegistry(ctx, subprocess.ProviderOptions{
		RunDir:      runDir,
		UserManager: s.Options.UserManager,
		Announce:    func(o subprocess.Owner) { logf("boot: process trees are owned by %s\n", o) },
	})
	if err != nil {
		logf("boot: owner record not kept: %v\n", err)
	}
	for _, l := range leftovers {
		logf("boot: left by an earlier host, not stopped: %s\n", l)
	}
	return procs
}

// launcherOps are the launcher layer's operations of the app's own words: web's
// --bind and --port merge into host.listen, so start-up, a reload and a second
// launch's preview compose the same address (DH-ADR-CLI-4). A bad flag fails the
// launch with listen/flag (status 64). headless's --replay inserts the one
// llm.replay entry over the scenario directory (K6, INV-G4); a refused --replay
// inserts nothing and the runner reports it (status 64).
func launcherOps(def profile.Definition, d launch.Data) ([]loader.Op, error) {
	if def.Name == profile.Headless {
		cfg, ok := headless.ReplayConfig(d.Words, d.Cwd, d.OS)
		if !ok {
			return nil, nil
		}
		raw, err := json.Marshal(cfg)
		if err != nil {
			return nil, err
		}
		return []loader.Op{profile.Insert("", loader.EntryOptions{ID: headless.ReplayEntryID, Name: replay.Name, Config: raw})}, nil
	}
	if def.Name != profile.Web {
		return nil, nil
	}
	patch, err := listen.AddressFlags(d.Words)
	if err != nil {
		return nil, err
	}
	var ops []loader.Op
	if patch != nil {
		op, err := profile.Merge(listen.Name, patch)
		if err != nil {
			return nil, err
		}
		op.Name = listen.Name
		ops = append(ops, op)
	}
	// --no-open turns host.launch's browser open off at boot, so the launch never
	// opens the system browser (which would spend the one-time launch token).
	if noOpen(d.Words) {
		op, err := profile.Merge(hostlaunch.Name, map[string]any{"open": false})
		if err != nil {
			return nil, err
		}
		op.Name = hostlaunch.Name
		ops = append(ops, op)
	}
	return ops, nil
}

// noOpen reports whether the web app's words carry --no-open before any "--".
func noOpen(words []string) bool {
	for _, w := range words {
		if w == "--" {
			return false
		}
		if w == "--no-open" {
			return true
		}
	}
	return false
}
