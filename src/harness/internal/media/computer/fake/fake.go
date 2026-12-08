// Package fake is an in-memory computer-use provider for tests: a fixed set of
// applications and windows, no process, no network and no desktop. It is not a
// provider the harness ships (DH-ADR-19).
package fake

import (
	"context"
	"fmt"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/media/computer"
)

// Provider serves Running applications, each with its Listed windows; every
// window's snapshot offers Refs. Calls records every call in order, as
// "<method> <app>/<window> <detail>".
type Provider struct {
	Name      string
	Targeting computer.Targeting
	Running   []computer.App
	Listed    map[computer.AppID][]computer.Window
	Refs      []string

	mu     sync.Mutex
	calls  []string
	closed int
}

func (p *Provider) record(f string, a ...any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, fmt.Sprintf(f, a...))
}

// Calls is every call received so far.
func (p *Provider) Calls() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.calls...)
}

// Closed counts Close calls.
func (p *Provider) Closed() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed
}

func (p *Provider) Info() computer.Info {
	n := p.Name
	if n == "" {
		n = "fake"
	}
	return computer.Info{Name: n, Version: "1", Targeting: p.Targeting}
}

func (p *Provider) Apps(context.Context) ([]computer.App, error) {
	p.record("apps")
	return append([]computer.App(nil), p.Running...), nil
}

func (p *Provider) Windows(_ context.Context, app computer.AppID) ([]computer.Window, error) {
	p.record("windows %s", app)
	return append([]computer.Window(nil), p.Listed[app]...), nil
}

func (p *Provider) Snapshot(_ context.Context, w computer.WindowRef, _ computer.SnapshotOptions) (computer.Tree, error) {
	p.record("snapshot %s/%s", w.App, w.Window)
	return computer.Tree{Text: "window " + w.Window, Refs: append([]string(nil), p.Refs...)}, nil
}

func (p *Provider) Screenshot(_ context.Context, w computer.WindowRef) (computer.Image, error) {
	p.record("screenshot %s/%s", w.App, w.Window)
	return computer.Image{MIME: "image/png", Width: 1, Height: 1}, nil
}

func (p *Provider) Click(_ context.Context, w computer.WindowRef, t computer.Target) error {
	p.record("click %s/%s %s", w.App, w.Window, t.Ref)
	return nil
}

func (p *Provider) Type(_ context.Context, w computer.WindowRef, t computer.Target, text string) error {
	p.record("type %s/%s %s %q", w.App, w.Window, t.Ref, text)
	return nil
}

func (p *Provider) Key(_ context.Context, w computer.WindowRef, chord string) error {
	p.record("key %s/%s %s", w.App, w.Window, chord)
	return nil
}

func (p *Provider) Scroll(_ context.Context, w computer.WindowRef, t computer.Target, dx, dy int) error {
	p.record("scroll %s/%s %s %d,%d", w.App, w.Window, t.Ref, dx, dy)
	return nil
}

func (p *Provider) Close(context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed++
	return nil
}
