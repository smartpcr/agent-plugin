package boot

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/plugins"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/watchdog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/permission"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// cleanups is the live tree watchdog's overdue cleanups (DH-D-BOOT-8), which
// config.Status lists; nil without a tree.
func (s *State) cleanups() func() []watchdog.Report {
	if h, ok := s.Host.(interface{ Overdue() []watchdog.Report }); ok {
		return h.Overdue
	}
	return nil
}

// startReload starts the validated reload of the layers (DH-D-BOOT-7) once the app
// is ready, when the profile reloads: a config.Service over the same stack, built
// from the bytes the boot read so a change saved since is seen at the first poll,
// and its watch. A rejected change is printed with its position and the running
// tree is left as it is. The agent presets are checked as one set
// (agentpreset.CheckTree), so an edit that breaks their inheritance or default is
// rejected whole. shutdown stops the watch before anything else.
func (s *State) startReload(ctx context.Context) {
	interval := s.Options.Profile.Reload
	if interval <= 0 || s.Service == nil {
		return
	}
	def, data := s.Options.Profile, s.Data
	opts := config.ServiceOptions{
		Stack: func(read config.ReadFile) ([]loader.Layer, []loader.Issue, error) {
			launcher, err := launcherOps(def, data)
			if err != nil {
				return nil, nil, err
			}
			return profile.Stack(def, profile.Sources{Home: data.Home, Overlays: data.Overlays, Safe: data.Safe, Launcher: launcher, Read: profile.ReadFile(read)})
		},
		Loader:    s.Service,
		Context:   s.root,
		Evaluator: s.evaluator,
		Required:  def.Required,
		Read:      layerReader(s.Options.Request.ReadFile),
		Baseline:  s.layerFiles,
		Cleanups:  s.cleanups(),
	}
	if s.catalog != nil {
		opts.Catalog = s.catalog
	}
	opts.TreeChecks = s.treeChecks()
	svc, err := config.NewService(opts)
	if err != nil {
		s.note("dsh: reload off: %v\n", err)
		return
	}
	svc.OnRejected(func(err error) { s.note("dsh: %v\n", err) })
	s.Config = svc
	s.reloads.Store(svc)
	var cat config.Catalog
	if s.catalog != nil {
		cat = s.catalog
	}
	if s.root != nil {
		if _, err := settings.Key.Provide(s.root, settings.New(svc, cat)); err != nil {
			s.note("dsh: settings form off: %v\n", err)
		}
		if _, err := plugins.LiveKey.Provide(s.root, plugins.Live{Config: svc, Required: def.Required}); err != nil {
			s.note("dsh: plugin listing off: %v\n", err)
		}
	}
	wctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		svc.Watch(wctx, interval)
	}()
	s.stopReload = func(budget time.Duration) {
		s.stopReload = nil
		svc.Close()
		cancel()
		done := make(chan struct{})
		go func() {
			wg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-s.Clock.After(forceReserve(budget)):
			s.note("dsh: a reload still running at shutdown was left to finish\n")
		}
	}
}

// layerOwner names the layer that supplied the composed entry of tree id id
// (inventory.LayersKey). The loader records the provenance of each composition it
// is handed with the tree itself (loader.Service.Provenance), so once a reload has
// reached it an entry is attributed to the layer of the application actually
// reconciling or settled, whichever order applications reach it in, and a change
// only accepted or queued attributes nothing early; before any, the start-up
// composition's. A loader without Provenance (the revision the go.mod pins for a
// GOWORK=off build) is read through its running tree instead: each entry there
// keeps the layer-file position it was decoded from (config.Service.Owner), which
// no application order can confuse.
func (s *State) layerOwner(id string) (string, bool) {
	if p, ok := any(s.Service).(provenanced); ok && s.Service != nil {
		if index := p.Provenance(); index != nil {
			return index.Owner(id, "")
		}
		return s.Index.Owner(id, "")
	}
	if svc := s.reloads.Load(); svc != nil {
		return svc.Owner(id)
	}
	return s.Index.Owner(id, "")
}

// provenanced is a loader that records the provenance of the composition it runs.
type provenanced interface{ Provenance() *loader.Index }

// treeChecks are the whole-tree rules the start-up tree and every reload are
// held to: the agent presets as one set (agentpreset.CheckTree) and each
// permission preset table (permission.CheckTree).
func (s *State) treeChecks() []config.TreeCheck {
	if s.catalog == nil {
		return []config.TreeCheck{agentpreset.CheckTree(nil, s.evaluator), permission.CheckTree()}
	}
	return []config.TreeCheck{agentpreset.CheckTree(s.catalog, s.evaluator), permission.CheckTree()}
}

// checkTree runs the whole-tree rules over the composed tree before the first
// apply, so a start-up tree is held to the rule a reload is: an agent preset set
// whose Default or Extends names no declaration, or whose inheritance closes a
// cycle, stops the launch (config/rejected, status 78) with every issue placed.
func (s *State) checkTree() error {
	var issues []loader.Issue
	for _, check := range s.treeChecks() {
		issues = append(issues, check(s.Composed)...)
	}
	if len(issues) == 0 {
		return nil
	}
	for _, issue := range issues {
		if s.Ring != nil {
			_, _ = fmt.Fprintf(s.Ring, "boot: tree issue: %s\n", issue.Error())
		}
	}
	return herr.Wrap(config.ReasonRejected, &loader.ParseError{Issues: issues}, "start-up tree rejected")
}

// note prints a line to the diagnostic stream and the log ring.
func (s *State) note(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	_, _ = fmt.Fprint(s.Stderr, line)
	if s.Ring != nil {
		_, _ = fmt.Fprint(s.Ring, line)
	}
}
