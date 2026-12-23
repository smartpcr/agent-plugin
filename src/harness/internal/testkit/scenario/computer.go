package scenario

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/fleet"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/computer"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/computermcp"
)

// ComputerMaxImage is the longest side, in pixels, of a screenshot the
// computer-use recipe asks the driver for.
const ComputerMaxImage = computermcp.MaxImageDimension

// ComputerUse is service:computer-use-desktop as a scenario drives it: the
// operator's computer-use MCP server started over stdio as the one entry of a
// private fleet and attached through computermcp.Attach, as x.computer.mcp
// attaches it (under a fixture's trusted launch plan, see startComputerUse), and a computer seam holding the adapter whose desktop
// lease is the user's DesktopLeaseFile, so it contends with every other dsh
// process on this desktop. A scenario uses it without importing those packages
// (the scenarioimport rule, DH-D-UTIL-8).
type ComputerUse struct {
	f       *fleet.Fleet
	a       *computermcp.Adapter
	s       *computer.Seam
	lease   string
	release func()
	cancel  context.CancelFunc
	done    <-chan struct{}
	// dispatched hears each recipe tool the adapter hands to the driver.
	dispatched chan string
	// sent hears each tools/call request written to the driver's standard
	// input.
	sent chan struct{}
}

// ComputerStatus is the seam's status with the adapter's start warnings.
type ComputerStatus struct {
	Available                              bool
	Provider, Version, Reason, LeaseHolder string
	Warnings                               []string
}

// ComputerApp is one running application.
type ComputerApp struct{ ID, Identity string }

// StartComputerUse is the preflight of service:computer-use-desktop: argv[0]
// is looked up as x.computer.mcp looks it up (computermcp.Program), the driver is started over stdio, and the adapter's
// start check runs (handshake, recipe tools and arguments, permissions without
// prompting). Its error names what is missing, with the reason code
// computer/unavailable (ReasonOf); the driver is then stopped. preGranted are
// the application identities the seam grants without asking.
func StartComputerUse(ctx context.Context, argv []string, preGranted []string) (*ComputerUse, error) {
	if len(argv) == 0 {
		return nil, computer.Unavailable("no driver command line")
	}
	path, err := computermcp.Program(argv[0], computermcp.CuaDriver)
	if err != nil {
		return nil, computer.Unavailable(err.Error())
	}
	lease, err := computer.DesktopLeaseFile()
	if err != nil {
		return nil, computer.Unavailable(err.Error())
	}
	return startComputerUse(ctx, append([]string{path}, argv[1:]...), preGranted, lease)
}

// ReasonOf is err's reason code ("computer/unavailable", ...), "" when none.
func ReasonOf(err error) string { return string(herr.Kind(err)) }

// startComputerUse starts the driver program argv under a trusted launch plan
// and attaches the adapter; lease is the desktop lease's lock file. The plan is
// a fixture's: production x.computer.mcp confines the driver by the helper
// policy dsh resolves, which only a dsh host can (scenarios check that start
// through the dsh binary); this helper exercises the recipe and the seam.
func startComputerUse(ctx context.Context, argv, preGranted []string, lease string) (*ComputerUse, error) {
	r := computermcp.CuaDriver
	c := &ComputerUse{f: fleet.New(fleet.Options{Version: "dsh-scenario"}), lease: lease}
	c.dispatched = make(chan string, 16)
	c.sent = make(chan struct{}, 16)
	c.a = computermcp.New(r, computermcp.Options{Stop: c.f.Close, Dispatched: func(tool string) {
		select {
		case c.dispatched <- tool:
		default:
		}
	}})
	e := fleet.Entry{Name: r.Name, Argv: argv,
		Launch: sandbox.Trusted("scenario: the operator's computer-use driver of service:computer-use-desktop"),
		Sent: func(msg []byte) {
			if bytes.Contains(msg, []byte(`"tools/call"`)) {
				select {
				case c.sent <- struct{}{}:
				default:
				}
			}
		}}
	actx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done, err := computermcp.Attach(actx, c.f, c.a, r, e)
	if err != nil {
		cancel()
		return nil, errors.Join(err, c.f.Close(context.WithoutCancel(ctx)))
	}
	c.cancel, c.done = cancel, done
	if c.s, c.release, err = c.seam(c.a, preGranted); err != nil {
		cancel()
		<-done
		return nil, errors.Join(err, c.f.Close(context.WithoutCancel(ctx)))
	}
	return c, nil
}

// seam is a computer seam over p sharing c's lease file.
func (c *ComputerUse) seam(p computer.Provider, preGranted []string) (*computer.Seam, func(), error) {
	s, err := computer.New(computer.Options{Config: computer.Config{PreGrantedApps: preGranted}, LeaseFile: c.lease})
	if err != nil {
		return nil, nil, err
	}
	release, err := s.Register(p)
	return s, release, err
}

// Close stops following the driver, then releases the seam's slot, which
// stops the driver; it fails when the stop is not confirmed or the slot stays
// held.
func (c *ComputerUse) Close() error {
	c.cancel()
	<-c.done
	c.release()
	if st := c.s.Status(); st.Reason != computer.NoProvider {
		return fmt.Errorf("the computer slot is still held: %s", st.Reason)
	}
	if n := c.f.Names(); len(n) != 0 {
		return fmt.Errorf("the driver is still listed: %v", n)
	}
	return nil
}

// AcquireElsewhere takes the desktop for session through a second seam over
// the same driver that shares only the desktop lease's lock file, as another
// dsh process does, and returns the reason code of a refusal ("computer/busy"
// while this one's lease is held), "" when it got the desktop.
func (c *ComputerUse) AcquireElsewhere(ctx context.Context, session string) (string, error) {
	other := computermcp.New(computermcp.CuaDriver, computermcp.Options{})
	if err := other.Start(ctx, computermcp.FleetDriver(c.f, computermcp.CuaDriver.Name)); err != nil {
		return "", err
	}
	s, release, err := c.seam(other, nil)
	if err != nil {
		return "", err
	}
	defer release()
	_, err = s.For(ctx, ref(session))
	return ReasonOf(err), nil
}

// Status is the seam's status.
func (c *ComputerUse) Status() ComputerStatus {
	st := c.s.Status()
	return ComputerStatus{Available: st.State == computer.StateAvailable, Provider: st.Provider, Version: st.Version,
		Reason: st.Reason, LeaseHolder: st.LeaseHolder, Warnings: c.a.Warnings()}
}

// RecipeMissing re-checks the running driver's tools against the recipe: ""
// when it lists every tool and argument, else what is missing.
func (c *ComputerUse) RecipeMissing() string {
	r := computermcp.CuaDriver
	return r.Missing(c.f.Tools(r.Name), c.a.Info().Version)
}

// ref is session's agent reference.
func ref(name string) agent.Ref { return agent.Ref{Session: session.ID(name), Incarnation: 1} }

// desktop is session's access; it takes the desktop lease.
func (c *ComputerUse) desktop(ctx context.Context, session string) (computer.Desktop, error) {
	return c.s.For(ctx, ref(session))
}

// Acquire takes the desktop for session and returns the reason code of a
// refusal ("computer/busy" while another session holds it), "" on success.
func (c *ComputerUse) Acquire(ctx context.Context, session string) string {
	_, err := c.desktop(ctx, session)
	return string(herr.Kind(err))
}

// Apps lists the running applications, as session.
func (c *ComputerUse) Apps(ctx context.Context, session string) ([]ComputerApp, error) {
	d, err := c.desktop(ctx, session)
	if err != nil {
		return nil, err
	}
	apps, err := d.Apps(ctx)
	out := make([]ComputerApp, 0, len(apps))
	for _, a := range apps {
		out = append(out, ComputerApp{ID: string(a.ID), Identity: a.Identity})
	}
	return out, err
}

// Windows lists the window ids of one listed application, as session; the
// seam's guard refuses a sensitive application's (a terminal's) windows.
func (c *ComputerUse) Windows(ctx context.Context, session, app string) ([]string, error) {
	d, err := c.desktop(ctx, session)
	if err != nil {
		return nil, err
	}
	ws, err := d.Windows(ctx, computer.AppID(app))
	ids := make([]string, 0, len(ws))
	for _, w := range ws {
		ids = append(ids, w.ID)
	}
	return ids, err
}

// Snapshot returns the text and the element refs of a window's snapshot, as
// session; the refs of an earlier snapshot of the window are then stale.
func (c *ComputerUse) Snapshot(ctx context.Context, session, app, window string) (string, []string, error) {
	d, err := c.desktop(ctx, session)
	if err != nil {
		return "", nil, err
	}
	tree, err := d.Snapshot(ctx, win(app, window), computer.SnapshotOptions{})
	return tree.Text, tree.Refs, err
}

// Screenshot returns the size and the byte count of a window's image.
func (c *ComputerUse) Screenshot(ctx context.Context, session, app, window string) (width, height, size int, err error) {
	d, err := c.desktop(ctx, session)
	if err != nil {
		return 0, 0, 0, err
	}
	img, err := d.Screenshot(ctx, win(app, window))
	return img.Width, img.Height, len(img.Data), err
}

func win(app, window string) computer.WindowRef {
	return computer.WindowRef{App: computer.AppID(app), Window: window}
}

// input runs one input call as session and returns the reason code of a
// refusal or failure ("" when delivered) and the error.
func (c *ComputerUse) input(ctx context.Context, session string, do func(computer.Desktop) error) (string, error) {
	d, err := c.desktop(ctx, session)
	if err == nil {
		err = do(d)
	}
	return ReasonOf(err), err
}

// Click clicks ref in a window as session.
func (c *ComputerUse) Click(ctx context.Context, session, app, window, elem string) (string, error) {
	return c.input(ctx, session, func(d computer.Desktop) error {
		return d.Click(ctx, win(app, window), computer.Target{Ref: elem})
	})
}

// ClickAt clicks the point (x, y) of a window's last screenshot as session.
func (c *ComputerUse) ClickAt(ctx context.Context, session, app, window string, x, y int) (string, error) {
	return c.input(ctx, session, func(d computer.Desktop) error {
		return d.Click(ctx, win(app, window), computer.Target{X: x, Y: y})
	})
}

// DriverClick sends a click on the driver's element token straight to the
// adapter, past the seam's listing check, so the driver's own answer to a
// token it no longer knows is what is mapped; it returns the reason code.
func (c *ComputerUse) DriverClick(ctx context.Context, app, window, token string) (string, error) {
	err := c.a.Click(ctx, win(app, window), computer.Target{Ref: token})
	return ReasonOf(err), err
}

// EndTurn ends session's turn: the desktop lease it holds is released.
func (c *ComputerUse) EndTurn(name string) { c.s.EndTurn(session.ID(name), 0) }

// Diagnostics are the adapter's and the driver entry's status, the driver's
// pid and the tail of its standard error, for a failure report.
func (c *ComputerUse) Diagnostics() string {
	st, _ := c.f.Status(computermcp.CuaDriver.Name)
	stderr, pid := c.f.Output(computermcp.CuaDriver.Name)
	return fmt.Sprintf("adapter %+v; driver entry %s generation %d attempt %d: %s; driver pid %d; driver stderr:\n%s",
		c.a.Status(), st.State, st.Generation, st.Attempt, st.Message, pid, stderr)
}

// DriverPid is the running driver's pid, 0 when none runs.
func (c *ComputerUse) DriverPid() int {
	_, pid := c.f.Output(computermcp.CuaDriver.Name)
	return pid
}

// ClickAtCancelledInFlight clicks at a point as session and cancels the click
// once the adapter has handed it to the driver and its tools/call request has
// been written to the driver's standard input; it returns the click's error
// and how long it took to return after the cancel. Every wait is bounded: an
// error names a click that never reached the driver within a minute, a click
// that did not return within bound of its cancel, or ctx ending first (the
// click is then cancelled and waited for at most bound).
func (c *ComputerUse) ClickAtCancelledInFlight(ctx context.Context, session, app, window string, x, y int, bound time.Duration) (time.Duration, error) {
	for len(c.dispatched) > 0 {
		<-c.dispatched
	}
	for len(c.sent) > 0 {
		<-c.sent
	}
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := c.ClickAt(cctx, session, app, window, x, y)
		done <- err
	}()
	// returned cancels the click and waits at most bound for it to return.
	returned := func() (time.Duration, error) {
		cancel()
		at := time.Now()
		limit := time.NewTimer(bound)
		defer limit.Stop()
		select {
		case err := <-done:
			return time.Since(at), err
		case <-limit.C:
			return time.Since(at), fmt.Errorf("the click did not return within %s of its cancel", bound)
		}
	}
	wait := time.NewTimer(time.Minute)
	defer wait.Stop()
	clicked := false
	for {
		var sent <-chan struct{}
		if clicked {
			sent = c.sent
		}
		select {
		case tool := <-c.dispatched:
			clicked = clicked || tool == "click"
		case <-sent:
			return returned()
		case err := <-done:
			return 0, fmt.Errorf("the click returned before it was cancelled in flight: %v", err)
		case <-wait.C:
			_, err := returned()
			return 0, fmt.Errorf("the click never reached the driver (after its cancel: %v)", err)
		case <-ctx.Done():
			_, err := returned()
			return 0, fmt.Errorf("%w before the click reached the driver (after its cancel: %v)", ctx.Err(), err)
		}
	}
}

// Type types text into ref ("" is the window's focus) as session.
func (c *ComputerUse) Type(ctx context.Context, session, app, window, elem, text string) (string, error) {
	return c.input(ctx, session, func(d computer.Desktop) error {
		return d.Type(ctx, win(app, window), computer.Target{Ref: elem}, text)
	})
}

// Key presses a key or a chord ("cmd+a") in a window as session.
func (c *ComputerUse) Key(ctx context.Context, session, app, window, chord string) (string, error) {
	return c.input(ctx, session, func(d computer.Desktop) error {
		return d.Key(ctx, win(app, window), chord)
	})
}

// Scroll scrolls at ref by dy lines (positive is down) as session.
func (c *ComputerUse) Scroll(ctx context.Context, session, app, window, elem string, dy int) (string, error) {
	return c.input(ctx, session, func(d computer.Desktop) error {
		return d.Scroll(ctx, win(app, window), computer.Target{Ref: elem}, 0, dy)
	})
}

// ClickPolicy is the seam's policy for a model's computer_click in a window
// at (1,1): the verdict ("allow", "ask", ...) and, when asked, the subject's
// kind and name.
func (c *ComputerUse) ClickPolicy(ctx context.Context, session, app, window string) (verdict, kind, name string) {
	args := fmt.Sprintf(`{"app":%q,"window":%q,"x":1,"y":1}`, app, window)
	d := c.s.Policy(ctx, tools.NewCall("scenario", computer.ToolClick, []byte(args), tools.OriginModel, "", ref(session), nil, nil))
	if d.Subject != nil {
		kind, name = string(d.Subject.Kind), d.Subject.Name
	}
	return string(d.Verdict), kind, name
}
