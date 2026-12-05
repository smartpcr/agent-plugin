package launch

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync/atomic"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	bootlaunch "github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/auth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/conversation"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	shellenv "github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/env"
)

// Name is the component's catalogue name.
const Name = "host.launch"

// WebURL is the managed variable host.launch contributes to the shell
// environment registry (shellenv): the listener's origin.
const WebURL = "DSH_WEB_URL"

// Key is the running host.launch.
var Key = cordis.NewServiceKey[*Host]("host.launch")

// optionsHook, set by tests, adjusts the options before Start.
var optionsHook func(*Options)

// Component is host.launch. Its runtime record goes under the launch home's run
// directory unless RunDir names another. It loads only beside a listener and host.auth, so a
// profile that binds no listener (headless, sdk) never writes a runtime record. The
// announcement waits for the listener's Ready; host.stop calls the boot App's
// Stop(Requested, 0); the peer rule and the work summary ask the boot tree's
// process registry. With a managed environment registry in the tree it declares
// DSH_WEB_URL, the origin. Unloading it removes the record, the socket and the
// variable.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	l, err := listen.Key.Get(ctx)
	if err != nil {
		return err
	}
	a, err := auth.Key.Get(ctx)
	if err != nil {
		return err
	}
	// A layer cannot know the home, so an empty RunDir is the launch's (home.Key).
	if layout, ok := home.Key.Lookup(ctx); ok && cfg.RunDir == "" && layout.Root() != "" {
		cfg.RunDir = layout.Run()
	}
	o := Options{Config: cfg, Origin: l.Origin(), Mint: published(a.Mint, l.Origin(), l.PublicURL()), Ready: l.Ready(), Terminal: terminal(os.Stderr),
		Warn: ctx.Logger().Warnf}
	if d, ok := bootlaunch.DataKey.Lookup(ctx); ok {
		o.Safe = d.Safe
	}
	if app, ok := bootlaunch.AppKey.Lookup(ctx); ok {
		o.Stop = func() { app.Stop(bootlaunch.Requested, 0) }
	}
	if procs, ok := bootlaunch.ProcessesKey.Lookup(ctx); ok && procs != nil {
		o.Trees = procs
		o.Work = func() Work { return Work{Commands: len(procs.Live())} }
	}
	// The office service is looked up per call: it may load after this. A
	// service that can probe is asked to in the background (one probe at a
	// time; host.status answers within the client's call timeout), so a
	// status read soon after names an engine no operation has run yet
	// (DH-E-MEDIA-2).
	var probing atomic.Bool
	o.Office = func() (office.Status, bool) {
		s, ok := office.Key.Lookup(ctx)
		if !ok || s == nil {
			return office.Status{}, false
		}
		if p, can := s.(interface {
			Current(context.Context) office.Status
		}); can && probing.CompareAndSwap(false, true) {
			go func() {
				defer probing.Store(false)
				p.Current(ctx.Lifetime())
			}()
		}
		return s.Status(), true
	}
	// The conversation commands are looked up per call: they may load after this.
	o.Release = func(rctx context.Context, id string) (bool, error) {
		cmds, ok := conversation.Key.Lookup(ctx)
		r, can := cmds.(conversation.Releaser)
		if !ok || !can {
			return false, nil
		}
		released, err := r.Release(rctx, session.ID(id))
		if errors.Is(err, conversation.ErrRunning) {
			return false, herr.Wrap(ReasonSessionBusy, err, "launch: session "+id+" is running a turn")
		}
		return released, err
	}
	if optionsHook != nil {
		optionsHook(&o)
	}
	var h *Host
	if _, err := ctx.Effect("runtime record and control endpoint", func() (cordis.Disposer, error) {
		var err error
		if h, err = Start(ctx.Lifetime(), o); err != nil {
			return nil, err
		}
		return h.Close, nil
	}); err != nil {
		return err
	}
	// DSH_WEB_URL is the origin, never a link, so a command can reach this host
	// and still has to sign in; it leaves with this fiber.
	if reg, ok := shellenv.Key.Lookup(ctx); ok && reg != nil {
		origin := o.Origin
		if _, err := shellenv.Mount(ctx, reg, shellenv.Contributor{Name: Name,
			Decls:  []shellenv.Decl{{Name: WebURL, Description: "the listening host's origin; it carries no credential"}},
			Values: func(context.Context) ([]string, error) { return []string{WebURL + "=" + origin}, nil }}); err != nil {
			return err
		}
	}
	_, err = Key.Provide(ctx, h)
	return err
}, cordis.WithInject(listen.Key.Name(), auth.Key.Name()))

// published is mint with each link under public in place of origin, so a host
// behind a prefix-stripping proxy prints the address the proxy publishes
// (DH-ADR-HOST-2 (d)); with no public URL it is mint. The token and the session
// audience stay the listener's own.
func published(mint func() (string, error), origin, public string) func() (string, error) {
	if public == "" {
		return mint
	}
	return func() (string, error) {
		link, err := mint()
		if err != nil {
			return "", err
		}
		if rest, ok := strings.CutPrefix(link, origin); ok {
			return public + rest, nil
		}
		return link, nil
	}
}

// terminal returns f only when it is a character device (a TTY or a console). A
// redirected stderr (a file, a pipe, a service journal) persists what it receives,
// and a launch link is a credential that leaves the host only on its own terminal,
// so such a host has no print channel.
func terminal(f *os.File) io.Writer {
	if f == nil {
		return nil
	}
	fi, err := f.Stat()
	if err != nil || fi.Mode()&os.ModeCharDevice == 0 {
		return nil
	}
	return f
}
