// Package tools is computer.tools (DH-D-MEDIA-6): the eight computer-use tools
// of the one catalogue (document-browser-computer.md §6.2) over
// computer.Service, and their prompt section. The names and schemas never
// change with the provider (DH-ADR-MEDIA-1). With no provider registered,
// every tool answers computer/unavailable naming what is missing.
package tools

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/computer"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// ListAppsIn is computer_list_apps' input: nothing.
type ListAppsIn struct{}

// AppIn is computer_list_windows' input.
type AppIn struct {
	App string `json:"app" dsh:"required"`
}

// WindowIn is the input of computer_snapshot and computer_screenshot.
type WindowIn struct {
	App    string `json:"app" dsh:"required"`
	Window string `json:"window" dsh:"required"`
}

// ClickIn is computer_click's input: a ref from the window's last snapshot, or
// a point in its last screenshot.
type ClickIn struct {
	App    string `json:"app" dsh:"required"`
	Window string `json:"window" dsh:"required"`
	Ref    string `json:"ref,omitempty"`
	X      int    `json:"x,omitempty"`
	Y      int    `json:"y,omitempty"`
}

// TypeIn is computer_type's input.
type TypeIn struct {
	App    string `json:"app" dsh:"required"`
	Window string `json:"window" dsh:"required"`
	Ref    string `json:"ref,omitempty"`
	X      int    `json:"x,omitempty"`
	Y      int    `json:"y,omitempty"`
	Text   string `json:"text" dsh:"required"`
}

// KeyIn is computer_key's input: a chord such as "cmd+s" or "Enter".
type KeyIn struct {
	App    string `json:"app" dsh:"required"`
	Window string `json:"window" dsh:"required"`
	Keys   string `json:"keys" dsh:"required"`
}

// ScrollIn is computer_scroll's input.
type ScrollIn struct {
	App    string `json:"app" dsh:"required"`
	Window string `json:"window" dsh:"required"`
	Ref    string `json:"ref,omitempty"`
	X      int    `json:"x,omitempty"`
	Y      int    `json:"y,omitempty"`
	DX     int    `json:"dx,omitempty"`
	DY     int    `json:"dy,omitempty"`
}

// Options are what a Set is built over; the functions are read at each call.
type Options struct {
	// Service is the computer service now mounted; false answers
	// computer/unavailable.
	Service func() (computer.Service, bool)
	// Store keeps screenshots as attachments; false refuses a screenshot.
	Store func() (*attachments.Store, bool)
	// Catalogue says whether the step's model accepts images, and its image
	// budget; nil accepts none.
	Catalogue func() *llm.Catalogue
}

// Set is the eight tools over Options.
type Set struct {
	o Options

	mu    sync.Mutex
	scale map[shotKey]shotSize // each window's latest screenshot, per agent
}

// shotKey is one agent's window.
type shotKey struct {
	agent       agent.Ref
	app, window string
}

// shotSize is a screenshot's size as the provider produced it and as it was
// stored for the model.
type shotSize struct{ dw, dh, sw, sh int }

// New is the tool set over o.
func New(o Options) *Set { return &Set{o: o, scale: map[shotKey]shotSize{}} }

// SectionName is the computer-use section of the system prompt.
const SectionName = "computer-tools"

// SectionText is the computer-use section.
const SectionText = "Computer use: computer_list_apps lists running applications; computer_list_windows lists one " +
	"application's windows. Every other computer_* tool takes app and window from your latest listing, and each " +
	"application needs the user's grant. Take a snapshot (refs) or a screenshot (points) before input; a result " +
	"says input was delivered, not that it worked, so observe again. When a tool answers computer/unavailable, " +
	"tell the user and do not try to control the desktop by other means."

const delivered = "; this says nothing of its effect: take a snapshot or a screenshot to see it"

// Declarations are the eight tools; every one is exclusive.
func (s *Set) Declarations() []*htools.Declaration {
	return []*htools.Declaration{
		htools.Define(htools.Spec[ListAppsIn, string]{Name: computer.ToolListApps, Run: s.ListApps,
			Description: "List the running applications: id, name and identity. Use an id as app in the other computer tools."}),
		htools.Define(htools.Spec[AppIn, string]{Name: computer.ToolListWindows, Run: s.ListWindows,
			Description: "List the windows of one application (app from computer_list_apps): id, title and size."}),
		htools.Define(htools.Spec[WindowIn, string]{Name: computer.ToolSnapshot, Run: s.Snapshot,
			Description: "Read a window's accessibility tree; actionable elements carry refs for click, type and scroll."}),
		htools.Define(htools.Spec[WindowIn, htools.Content]{Name: computer.ToolScreenshot, Run: s.Screenshot,
			Description: "Take a screenshot of one window; a point in it can be a click, type or scroll target."}),
		htools.Define(htools.Spec[ClickIn, string]{Name: computer.ToolClick, Run: s.Click,
			Description: "Click in a window at a ref from its last snapshot, or at x,y in its last screenshot."}),
		htools.Define(htools.Spec[TypeIn, string]{Name: computer.ToolType, Run: s.Type,
			Description: "Type text into a window, at a ref or a point, or where its focus is."}),
		htools.Define(htools.Spec[KeyIn, string]{Name: computer.ToolKey, Run: s.Key,
			Description: "Press a key or chord (for example \"Enter\" or \"cmd+s\") in a window."}),
		htools.Define(htools.Spec[ScrollIn, string]{Name: computer.ToolScroll, Run: s.Scroll,
			Description: "Scroll a window by dx,dy at a ref or a point."}),
	}
}

// desktop is run's session's access to the desktop: computer/unavailable with
// no service or no provider, computer/busy while another session holds it.
func (s *Set) desktop(ctx context.Context, run htools.Run) (computer.Desktop, error) {
	svc, err := s.service()
	if err != nil {
		return nil, err
	}
	return svc.For(ctx, run.Agent)
}

// service is the mounted computer service, computer/unavailable with none; it
// takes no lease.
func (s *Set) service() (computer.Service, error) {
	if s.o.Service == nil {
		return nil, computer.Unavailable(computer.NoProvider)
	}
	svc, ok := s.o.Service()
	if !ok || svc == nil {
		return nil, computer.Unavailable(computer.NoProvider)
	}
	return svc, nil
}

func ref(app, window string) computer.WindowRef {
	return computer.WindowRef{App: computer.AppID(app), Window: window}
}

// ListApps lists the running applications.
func (s *Set) ListApps(ctx context.Context, _ ListAppsIn, run htools.Run) (string, error) {
	d, err := s.desktop(ctx, run)
	if err != nil {
		return "", err
	}
	apps, err := d.Apps(ctx)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, a := range apps {
		fmt.Fprintf(&b, "%s: %s (%s)", a.ID, a.Name, a.Identity)
		if a.Kind != computer.KindOrdinary {
			fmt.Fprintf(&b, " [%s: refused unless the operator allows it]", a.Kind)
		}
		b.WriteByte('\n')
	}
	return b.String(), nil
}

// ListWindows lists one application's windows.
func (s *Set) ListWindows(ctx context.Context, in AppIn, run htools.Run) (string, error) {
	d, err := s.desktop(ctx, run)
	if err != nil {
		return "", err
	}
	ws, err := d.Windows(ctx, computer.AppID(in.App))
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, w := range ws {
		fmt.Fprintf(&b, "%s: %q %dx%d\n", w.ID, w.Title, w.Width, w.Height)
	}
	return b.String(), nil
}

// Snapshot reads a window's accessibility tree.
func (s *Set) Snapshot(ctx context.Context, in WindowIn, run htools.Run) (string, error) {
	d, err := s.desktop(ctx, run)
	if err != nil {
		return "", err
	}
	t, err := d.Snapshot(ctx, ref(in.App, in.Window), computer.SnapshotOptions{})
	return t.Text, err
}

var invalid = herr.Reason(htools.CodeInvalidArguments)

// Screenshot takes a window's screenshot and returns it as an attachment,
// within the image budget of the step's model; a model that takes no images
// is refused before the provider is asked for one. Those local refusals come
// before the desktop lease is taken, so they leave the desktop free.
func (s *Set) Screenshot(ctx context.Context, in WindowIn, run htools.Run) (htools.Content, error) {
	svc, err := s.service()
	if err != nil {
		return htools.Content{}, err
	}
	if svc.Status().Reason == computer.NoProvider {
		return htools.Content{}, computer.Unavailable(computer.NoProvider)
	}
	budget, ok := s.imageBudget(run)
	if !ok {
		return htools.Content{}, herr.New(invalid,
			"computer_screenshot returns an image and this conversation's model does not accept image input; use computer_snapshot")
	}
	var store *attachments.Store
	if s.o.Store != nil {
		store, _ = s.o.Store()
	}
	if store == nil {
		return htools.Content{}, herr.New(computer.ReasonUnsupported, "computer_screenshot: no attachment store is mounted to keep the screenshot")
	}
	d, err := svc.For(ctx, run.Agent)
	if err != nil {
		return htools.Content{}, err
	}
	img, err := d.Screenshot(ctx, ref(in.App, in.Window))
	if err != nil {
		return htools.Content{}, err
	}
	a, err := attachments.AdmitImage(ctx, img.Data, admission(budget))
	if err != nil {
		return htools.Content{}, err
	}
	// TargetBytes is what admission aims for, not a bound it guarantees.
	if budget.MaxBytes > 0 && int64(len(a.Data)) > budget.MaxBytes {
		return htools.Content{}, herr.Newf(invalid,
			"the screenshot is %d bytes as an image, over this model's %d; use computer_snapshot", len(a.Data), budget.MaxBytes)
	}
	ir, err := store.SaveAdmitted(ctx, "screenshot.png", a)
	if err != nil {
		return htools.Content{}, err
	}
	s.mu.Lock()
	k := shotKey{run.Agent, in.App, in.Window}
	if img.Width > 0 && img.Height > 0 && ir.Width > 0 && ir.Height > 0 {
		s.scale[k] = shotSize{img.Width, img.Height, ir.Width, ir.Height}
	} else {
		delete(s.scale, k)
	}
	s.mu.Unlock()
	return htools.Content{Parts: []vocab.Part{
		vocab.TextPart(fmt.Sprintf("Screenshot of window %s of %s (%dx%d); it may show secrets.", in.Window, in.App, ir.Width, ir.Height)),
		vocab.ImagePart(ir.MediaType, ir.Ref.String()),
	}}, nil
}

// imageBudget is the image budget of run's step's model, false when it accepts
// no image.
func (s *Set) imageBudget(run htools.Run) (llm.ImageBudget, bool) {
	t, ok := run.Target()
	if !ok || s.o.Catalogue == nil || t.Model.Route == "" {
		return llm.ImageBudget{}, false
	}
	cat := s.o.Catalogue()
	if cat == nil {
		return llm.ImageBudget{}, false
	}
	e, err := cat.Lookup(t.Model.Route)
	return e.Images, err == nil && e.Images.Accepts()
}

// admission is the store's image limits lowered to the model's budget.
func admission(b llm.ImageBudget) attachments.ImageLimits {
	l := attachments.DefaultImageLimits
	if b.MaxEdge > 0 && b.MaxEdge < l.MaxLongEdge {
		l.MaxLongEdge = b.MaxEdge
		l.BudgetPixels = min(l.BudgetPixels, int64(b.MaxEdge)*int64(b.MaxEdge))
	}
	if b.MaxBytes > 0 && b.MaxBytes < int64(l.TargetBytes) {
		l.TargetBytes = int(b.MaxBytes)
	}
	return l
}

// at is the target of an input call. A point is in the window's latest
// screenshot as stored for the model; it is scaled by the ratio of the image
// the provider produced to that stored image.
func (s *Set) at(run htools.Run, app, window, r string, x, y int) computer.Target {
	if r != "" {
		return computer.Target{Ref: r, X: x, Y: y}
	}
	s.mu.Lock()
	z, ok := s.scale[shotKey{run.Agent, app, window}]
	s.mu.Unlock()
	if ok {
		x, y = (x*z.dw+z.sw/2)/z.sw, (y*z.dh+z.sh/2)/z.sh
	}
	return computer.Target{X: x, Y: y}
}

// Click clicks in a window.
func (s *Set) Click(ctx context.Context, in ClickIn, run htools.Run) (string, error) {
	return s.input(ctx, run, "click", in.App, in.Window, func(d computer.Desktop) error {
		return d.Click(ctx, ref(in.App, in.Window), s.at(run, in.App, in.Window, in.Ref, in.X, in.Y))
	})
}

// Type types text into a window.
func (s *Set) Type(ctx context.Context, in TypeIn, run htools.Run) (string, error) {
	return s.input(ctx, run, "text", in.App, in.Window, func(d computer.Desktop) error {
		return d.Type(ctx, ref(in.App, in.Window), s.at(run, in.App, in.Window, in.Ref, in.X, in.Y), in.Text)
	})
}

// Key presses a chord in a window.
func (s *Set) Key(ctx context.Context, in KeyIn, run htools.Run) (string, error) {
	return s.input(ctx, run, "keys "+in.Keys, in.App, in.Window, func(d computer.Desktop) error {
		return d.Key(ctx, ref(in.App, in.Window), in.Keys)
	})
}

// Scroll scrolls a window.
func (s *Set) Scroll(ctx context.Context, in ScrollIn, run htools.Run) (string, error) {
	return s.input(ctx, run, "scroll", in.App, in.Window, func(d computer.Desktop) error {
		return d.Scroll(ctx, ref(in.App, in.Window), s.at(run, in.App, in.Window, in.Ref, in.X, in.Y), in.DX, in.DY)
	})
}

// input runs one input call. A cancelled call's outcome is unknown, and says so.
func (s *Set) input(ctx context.Context, run htools.Run, what, app, window string, f func(computer.Desktop) error) (string, error) {
	d, err := s.desktop(ctx, run)
	if err != nil {
		return "", err
	}
	if err := f(d); err != nil {
		if ctx.Err() != nil {
			return "", fmt.Errorf("the %s was cancelled and may or may not have been delivered; observe the window before retrying: %w", what, err)
		}
		return "", err
	}
	return fmt.Sprintf("Delivered the %s to window %s of %s%s.", what, window, app, delivered), nil
}
