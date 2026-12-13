package scenario

import (
	"context"
	"errors"
	"fmt"
	"os/exec"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/fleet"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/computer"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/computermcp"
)

// ComputerMaxImage is the longest side, in pixels, of a screenshot the
// computer-use recipe asks the driver for.
const ComputerMaxImage = computermcp.MaxImageDimension

// ComputerUse is service:computer-use-desktop as a scenario drives it: the
// operator's computer-use MCP server started as the one entry of a private
// fleet, exactly as x.computer.mcp starts it, the adapter over it through the
// Cua Driver recipe, and a computer seam holding the adapter. A scenario uses it
// without importing those packages (the scenarioimport rule, DH-D-UTIL-8).
type ComputerUse struct {
	f       *fleet.Fleet
	a       *computermcp.Adapter
	s       *computer.Seam
	release func()
}

// ComputerStatus is the seam's status with the adapter's start warnings.
type ComputerStatus struct {
	Available                               bool
	Provider, Version, Reason, LeaseHolder string
	Warnings                                []string
}

// ComputerApp is one running application and its windows' ids.
type ComputerApp struct {
	ID, Identity string
	Windows      []string
}

// StartComputerUse is the preflight of service:computer-use-desktop: argv[0]
// is looked up on PATH, the driver is started, and the adapter's start check
// runs (handshake, recipe tools and arguments, permissions without prompting).
// Its error names what is missing; the driver is then stopped. preGranted are
// the application identities the seam grants without asking.
func StartComputerUse(ctx context.Context, argv []string, preGranted []string) (*ComputerUse, error) {
	if len(argv) == 0 {
		return nil, errors.New("no driver command line")
	}
	path, err := exec.LookPath(argv[0])
	if err != nil {
		return nil, err
	}
	return startComputerUse(ctx, fleet.Entry{Name: computermcp.CuaDriver.Name, Argv: append([]string{path}, argv[1:]...)}, preGranted)
}

// startComputerUse starts the driver entry e and attaches the adapter.
func startComputerUse(ctx context.Context, e fleet.Entry, preGranted []string) (*ComputerUse, error) {
	r := computermcp.CuaDriver
	c := &ComputerUse{f: fleet.New(fleet.Options{Version: "dsh-scenario"})}
	if err := c.f.Add(ctx, e); err != nil {
		return nil, errors.Join(fmt.Errorf("%s did not start: %w", r.Driver, err), c.f.Close(context.WithoutCancel(ctx)))
	}
	if err := c.attach(ctx, preGranted); err != nil {
		return nil, err
	}
	return c, nil
}

// attach starts the adapter over the fleet's driver and registers it in a seam.
func (c *ComputerUse) attach(ctx context.Context, preGranted []string) error {
	r := computermcp.CuaDriver
	c.a = computermcp.New(r, computermcp.Options{Stop: c.f.Close})
	if err := c.a.Start(ctx, computermcp.FleetDriver(c.f, r.Name)); err != nil {
		return errors.Join(err, c.f.Close(context.WithoutCancel(ctx)))
	}
	s, err := computer.New(computer.Options{Config: computer.Config{PreGrantedApps: preGranted}})
	if err == nil {
		c.release, err = s.Register(c.a)
	}
	if err != nil {
		return errors.Join(err, c.f.Close(context.WithoutCancel(ctx)))
	}
	c.s = s
	return nil
}

// Close releases the seam's slot, which stops the driver; it fails when the
// stop is not confirmed or the slot stays held.
func (c *ComputerUse) Close() error {
	c.release()
	if st := c.s.Status(); st.Reason != computer.NoProvider {
		return fmt.Errorf("the computer slot is still held: %s", st.Reason)
	}
	return nil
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
func ref(session string) agent.Ref { return agent.Ref{Session: session, Incarnation: 1} }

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

// Apps lists the running applications with their windows, as session.
func (c *ComputerUse) Apps(ctx context.Context, session string) ([]ComputerApp, error) {
	d, err := c.desktop(ctx, session)
	if err != nil {
		return nil, err
	}
	apps, err := d.Apps(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ComputerApp, 0, len(apps))
	for _, a := range apps {
		ws, err := d.Windows(ctx, a.ID)
		if err != nil {
			return nil, err
		}
		app := ComputerApp{ID: string(a.ID), Identity: a.Identity}
		for _, w := range ws {
			app.Windows = append(app.Windows, w.ID)
		}
		out = append(out, app)
	}
	return out, nil
}

// Snapshot returns the element refs of a window's snapshot, as session.
func (c *ComputerUse) Snapshot(ctx context.Context, session, app, window string) ([]string, error) {
	d, err := c.desktop(ctx, session)
	if err != nil {
		return nil, err
	}
	tree, err := d.Snapshot(ctx, computer.WindowRef{App: computer.AppID(app), Window: window}, computer.SnapshotOptions{})
	return tree.Refs, err
}

// Screenshot returns the size and the byte count of a window's image.
func (c *ComputerUse) Screenshot(ctx context.Context, session, app, window string) (width, height, size int, err error) {
	d, err := c.desktop(ctx, session)
	if err != nil {
		return 0, 0, 0, err
	}
	img, err := d.Screenshot(ctx, computer.WindowRef{App: computer.AppID(app), Window: window})
	return img.Width, img.Height, len(img.Data), err
}

// Click clicks ref in a window as session and returns the reason code of a
// refusal ("" when delivered) and the error.
func (c *ComputerUse) Click(ctx context.Context, session, app, window, elem string) (string, error) {
	d, err := c.desktop(ctx, session)
	if err == nil {
		err = d.Click(ctx, computer.WindowRef{App: computer.AppID(app), Window: window}, computer.Target{Ref: elem})
	}
	return string(herr.Kind(err)), err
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
