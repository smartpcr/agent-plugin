// Package browsercdp is the provider "cdp" of the browser-use slot (C204,
// DH-D-XCUA-2, x-cua-browser-voice.md §6.1): it drives the installed stable
// Chrome over the DevTools protocol with chromedp, one browser and one private
// profile per session, over an inherited pipe and never a port. It asks the
// seam's guard before every document request of a tab or a frame in one, denies
// every download, and names a page's password and one-time-code fields. In attach
// mode it works in tabs of its own in the browser at the configured endpoint, and
// leaves the documents of the user's tabs alone. Package launch finds, starts,
// stops and sweeps the browser.
package browsercdp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	cdpbrowser "github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/remote"

	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/schema"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/browsercdp/launch"
)

// ProviderName is the provider's name in the slot.
const ProviderName = "cdp"

// The defaults of startTimeout and callTimeout.
const (
	DefaultStartTimeout = 30 * time.Second
	DefaultCallTimeout  = 30 * time.Second
)

// Config is x.browser.cdp's configuration (x-cua-browser-voice.md §6.2).
type Config struct {
	// Path is the Chrome to start; unset, the installed stable one.
	Path string `json:"path,omitempty"`
	// Headless runs the browser without a window (true when unset).
	Headless *bool `json:"headless,omitempty"`
	// StartTimeout bounds a browser's start until it answers.
	StartTimeout time.Duration `json:"startTimeout,omitempty"`
	// CallTimeout bounds one call.
	CallTimeout time.Duration `json:"callTimeout,omitempty"`
}

type configJSON Config

// MarshalJSON writes the fields as schema.Marshal does.
func (c Config) MarshalJSON() ([]byte, error) { return schema.Marshal(configJSON(c)) }

// UnmarshalJSON decodes strictly.
func (c *Config) UnmarshalJSON(b []byte) error { return schema.Unmarshal(b, (*configJSON)(c)) }

// Validate refuses a relative path and a negative timeout.
func (c Config) Validate() error {
	if c.Path != "" && !filepath.IsAbs(c.Path) {
		return fmt.Errorf("x.browser.cdp: path %q is not absolute", c.Path)
	}
	if c.StartTimeout < 0 {
		return fmt.Errorf("x.browser.cdp: startTimeout %v is negative", c.StartTimeout)
	}
	if c.CallTimeout < 0 {
		return fmt.Errorf("x.browser.cdp: callTimeout %v is negative", c.CallTimeout)
	}
	return nil
}

func (c Config) headless() bool { return c.Headless == nil || *c.Headless }

// Options build a Provider.
type Options struct {
	Config Config
	// RunDir is the run directory of the harness home (home.Layout.Run()).
	RunDir string
	// Plan is the launch plan of one browser: its process tree is unconfined by
	// decision and reported so (DH-ADR-XCUA-2).
	Plan func(ctx context.Context) (sandbox.Launch, error)
	// Secrets names the secrets the browser's environment must not hold.
	Secrets subprocess.SecretNames
	// HostRules is launch.Options.HostRules, for tests.
	HostRules string
}

// Provider is the provider "cdp".
type Provider struct {
	o    Options
	root *launch.Root

	mu     sync.Mutex
	closed bool
	// chromes are the started browsers not yet confirmed gone.
	chromes map[*launch.Chrome]bool
}

var _ browser.Provider = (*Provider)(nil)

// New makes a provider with its own directory of profiles under o.RunDir. It
// starts nothing.
func New(o Options) (*Provider, error) {
	if err := o.Config.Validate(); err != nil {
		return nil, err
	}
	if o.Plan == nil {
		return nil, errors.New("x.browser.cdp: no launch plan")
	}
	if o.Config.StartTimeout == 0 {
		o.Config.StartTimeout = DefaultStartTimeout
	}
	if o.Config.CallTimeout == 0 {
		o.Config.CallTimeout = DefaultCallTimeout
	}
	root, err := launch.OpenRoot(o.RunDir)
	if err != nil {
		return nil, err
	}
	return &Provider{o: o, root: root, chromes: map[*launch.Chrome]bool{}}, nil
}

// Info names the provider; the version is the session's (Versioned).
func (p *Provider) Info() browser.Info { return browser.Info{Name: ProviderName} }

// Open starts a browser on a fresh profile (launch) or connects to the
// configured one (attach). A browser that does not answer within startTimeout
// is stopped and its profile removed.
func (p *Provider) Open(ctx context.Context, req browser.OpenRequest) (browser.Browser, error) {
	ctx, cancel := context.WithTimeout(ctx, p.o.Config.StartTimeout)
	defer cancel()
	if req.Mode == browser.ModeAttach {
		life, end := context.WithCancel(context.Background())
		alloc, stop := remote.NewAllocator(life, req.AttachEndpoint)
		s, err := connect(ctx, p.o.Config, req, alloc, func() { stop(); end() })
		if err != nil {
			return nil, browser.Unavailable(fmt.Sprintf("the browser at the attach endpoint did not answer: %v", err))
		}
		return s, nil
	}
	c, err := p.start(ctx)
	if err != nil {
		return nil, err
	}
	alloc, stop := chromedp.NewAllocatorContext(context.Background(), pipeAllocator{c})
	s, err := connect(ctx, p.o.Config, req, alloc, stop)
	if err != nil {
		cause := fmt.Sprintf("Chrome started but did not answer on its pipe: %v", err)
		if out := c.Stderr(); out != "" {
			cause += "; it wrote: " + out
		}
		return nil, errors.Join(browser.Unavailable(cause), p.stop(context.WithoutCancel(ctx), c))
	}
	s.stop = func(ctx context.Context) error { return p.stop(ctx, c) }
	return s, nil
}

func (p *Provider) start(ctx context.Context) (*launch.Chrome, error) {
	path, err := launch.Find(p.o.Config.Path)
	if err != nil {
		return nil, err
	}
	plan, err := p.o.Plan(ctx)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, browser.Unavailable("the cdp provider is closed")
	}
	c, err := launch.Start(ctx, launch.Options{
		Path: path, Profiles: p.root.Dir(), Launch: plan, Headed: !p.o.Config.headless(), HostRules: p.o.HostRules,
		Env: subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{Secrets: p.o.Secrets}),
	})
	if err != nil {
		return nil, herr.Wrap(browser.ReasonUnavailable, err, "Chrome could not be started")
	}
	p.chromes[c] = true
	return c, nil
}

// stop ends c; one not confirmed gone stays owned, and Close tries it again.
func (p *Provider) stop(ctx context.Context, c *launch.Chrome) error {
	if err := c.Stop(ctx); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.chromes, c)
	return nil
}

// Close stops every browser still owned, then removes the provider's profiles.
// While one is not confirmed gone the directory stays, for the next Sweep.
func (p *Provider) Close(ctx context.Context) error {
	p.mu.Lock()
	p.closed = true
	left := make([]*launch.Chrome, 0, len(p.chromes))
	for c := range p.chromes {
		left = append(left, c)
	}
	p.mu.Unlock()
	var errs []error
	for _, c := range left {
		errs = append(errs, p.stop(ctx, c))
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.root == nil {
		return nil
	}
	if err := p.root.Close(); err != nil {
		return err
	}
	p.root = nil
	return nil
}

// pipeAllocator hands chromedp the pipe of a browser launch has started; it
// starts and ends no process itself.
type pipeAllocator struct{ c *launch.Chrome }

func (a pipeAllocator) Allocate(ctx context.Context, opts ...chromedp.BrowserOption) (*chromedp.Browser, error) {
	r, w := a.c.Pipe()
	return chromedp.NewBrowserTransport(ctx, chromedp.NewPipeConn(r, w), opts...)
}

func (pipeAllocator) Wait() {}

// version asks the browser for its version, the first command of a session.
func version(root context.Context) (string, error) {
	v, err := chromedp.CallBrowser(root, cdpbrowser.GetVersion, cdp.Empty{})
	return v.Product, err
}
