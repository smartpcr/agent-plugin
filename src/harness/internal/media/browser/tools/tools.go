// Package tools is browser.tools (DH-D-MEDIA-5): the one catalogue of nine
// browser tools over the browser service, whatever provider fills its slot
// (DH-ADR-MEDIA-1). Every tool is exclusive. A target is an element ref from
// the tab's last snapshot or a point in its last screenshot; a screenshot is an
// image part by attachment reference. A result says input was delivered, never
// that it had the intended effect.
package tools

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Name is the component's catalogue name.
const Name = "browser.tools"

// The tools' inputs. Field names are the ones the seam's policy listener and
// guard read (url, tab, action, ref).
type (
	NavigateIn struct {
		URL string `json:"url" dsh:"required"`
		Tab string `json:"tab,omitempty"`
	}
	TabsIn struct {
		// Action is list, new, select or close.
		Action string `json:"action" dsh:"required"`
		Tab    string `json:"tab,omitempty"`
	}
	SnapshotIn struct {
		Tab string `json:"tab,omitempty"`
	}
	ScreenshotIn struct {
		Tab      string `json:"tab,omitempty"`
		FullPage bool   `json:"full_page,omitempty"`
	}
	// TargetIn is a ref from the last snapshot or, with no ref, a point in
	// the last screenshot.
	TargetIn struct {
		Tab string `json:"tab,omitempty"`
		Ref string `json:"ref,omitempty"`
		X   int    `json:"x,omitempty"`
		Y   int    `json:"y,omitempty"`
	}
	TypeIn struct {
		Tab    string `json:"tab,omitempty"`
		Ref    string `json:"ref,omitempty"`
		X      int    `json:"x,omitempty"`
		Y      int    `json:"y,omitempty"`
		Text   string `json:"text" dsh:"required"`
		Submit bool   `json:"submit,omitempty"`
	}
	PressKeyIn struct {
		Tab string `json:"tab,omitempty"`
		Key string `json:"key" dsh:"required"`
	}
	ScrollIn struct {
		Tab string `json:"tab,omitempty"`
		Ref string `json:"ref,omitempty"`
		X   int    `json:"x,omitempty"`
		Y   int    `json:"y,omitempty"`
		DX  int    `json:"dx,omitempty"`
		DY  int    `json:"dy,omitempty"`
	}
	WaitForIn struct {
		Tab       string `json:"tab,omitempty"`
		Text      string `json:"text" dsh:"required"`
		Gone      bool   `json:"gone,omitempty"`
		TimeoutMS int    `json:"timeout_ms,omitempty"`
	}
)

// browser_wait_for's timeout: DefaultWait when none is given, at most MaxWait.
const (
	DefaultWait = 5 * time.Second
	MaxWait     = 30 * time.Second
)

// Options are what a Set is built over; each function is read at every call,
// so a service mounted later, or replaced, is the one used.
type Options struct {
	// Service is the browser service now mounted; false answers
	// browser/unavailable.
	Service func() (browser.Service, bool)
	// Store keeps screenshots as attachments; false refuses a screenshot.
	Store func() (*attachments.Store, bool)
	// Catalogue says whether the step's model accepts images, and its image
	// budget; nil accepts none.
	Catalogue func() *llm.Catalogue
}

// Set is the nine tools over Options.
type Set struct{ o Options }

// New is the tool set over o.
func New(o Options) *Set { return &Set{o: o} }

func (s *Set) browser(ctx context.Context, run htools.Run) (browser.Browser, error) {
	if s.o.Service != nil {
		if svc, ok := s.o.Service(); ok && svc != nil {
			return svc.For(ctx, run.Agent)
		}
	}
	return nil, browser.Unavailable("no browser.service component is loaded")
}

// define declares one exclusive browser tool (no Overlap) whose body runs on
// the calling session's browser.
func define[In any](s *Set, name, desc string, body func(context.Context, browser.Browser, In, htools.Run) (htools.Content, error)) *htools.Declaration {
	return htools.Define(htools.Spec[In, htools.Content]{
		Name: name, Description: desc, Effects: []htools.Effect{htools.EffectNetwork},
		Run: func(ctx context.Context, in In, run htools.Run) (htools.Content, error) {
			return use(ctx, s, in, run, body)
		},
	})
}

// use runs body on run's session's browser. A fresh browser after an earlier
// one (a resume, a fork, a lost or idle-closed browser) says so first in its
// first successful result.
func use[In any](ctx context.Context, s *Set, in In, run htools.Run, body func(context.Context, browser.Browser, In, htools.Run) (htools.Content, error)) (htools.Content, error) {
	b, err := s.browser(ctx, run)
	if err != nil {
		return htools.Content{}, err
	}
	c, err := body(ctx, b, in, run)
	if err != nil {
		return c, err
	}
	if n := browser.TakeNotice(b); n != "" {
		c.Parts = append([]vocab.Part{vocab.TextPart(n)}, c.Parts...)
	}
	return c, nil
}

func text(format string, a ...any) htools.Content {
	return htools.Content{Parts: []vocab.Part{vocab.TextPart(fmt.Sprintf(format, a...))}}
}

func describe(ref string, x, y int) string {
	if ref != "" {
		return "ref " + ref
	}
	return fmt.Sprintf("point (%d, %d)", x, y)
}

const delivered = " The input was delivered; take a snapshot to see its effect."

var invalid = herr.Reason(htools.CodeInvalidArguments)

// Declarations are the nine tools of the one catalogue, each exclusive.
func (s *Set) Declarations() []*htools.Declaration {
	return []*htools.Declaration{
		define(s, browser.ToolNavigate, "Open an http or https URL in a browser tab (default: the active tab).",
			func(ctx context.Context, b browser.Browser, in NavigateIn, _ htools.Run) (htools.Content, error) {
				p, err := b.Navigate(ctx, in.Tab, in.URL)
				if err != nil {
					return htools.Content{}, err
				}
				return text("Tab %s shows %s (%q).", p.Tab, p.URL, p.Title), nil
			}),
		define(s, browser.ToolTabs, "List, open (new), select or close browser tabs; select and close name a tab.",
			func(ctx context.Context, b browser.Browser, in TabsIn, _ htools.Run) (htools.Content, error) {
				a := browser.TabAction(in.Action)
				if a != browser.TabList && a != browser.TabNew && a != browser.TabSelect && a != browser.TabClose {
					return htools.Content{}, herr.Newf(invalid, "action %q is not list, new, select or close", in.Action)
				}
				tabs, err := b.Tabs(ctx, browser.TabOp{Action: a, Tab: in.Tab})
				if err != nil {
					return htools.Content{}, err
				}
				var sb strings.Builder
				fmt.Fprintf(&sb, "%d tab(s):", len(tabs))
				for _, t := range tabs {
					mark := ""
					if t.Active {
						mark = " (active)"
					}
					fmt.Fprintf(&sb, "\n%s%s %s %q", t.ID, mark, t.URL, t.Title)
				}
				return text("%s", sb.String()), nil
			}),
		define(s, browser.ToolSnapshot, "Read a tab's page as accessibility text; actionable elements carry a ref for click, type and scroll, valid until the next snapshot.",
			snapshot),
		define(s, browser.ToolScreenshot, "Take a screenshot of a tab as an image; a point in it can be the target of click, type and scroll.",
			s.shot),
		define(s, browser.ToolClick, "Click an element (ref from the last snapshot) or a point (x, y) in the last screenshot.",
			func(ctx context.Context, b browser.Browser, in TargetIn, _ htools.Run) (htools.Content, error) {
				if err := b.Click(ctx, in.Tab, browser.Target{Ref: in.Ref, X: in.X, Y: in.Y}); err != nil {
					return htools.Content{}, err
				}
				return text("Clicked %s.%s", describe(in.Ref, in.X, in.Y), delivered), nil
			}),
		define(s, browser.ToolType, "Type text into an element or a point; submit presses Enter after it. Password and one-time-code fields are refused.",
			func(ctx context.Context, b browser.Browser, in TypeIn, _ htools.Run) (htools.Content, error) {
				if err := b.Type(ctx, in.Tab, browser.Target{Ref: in.Ref, X: in.X, Y: in.Y}, in.Text, in.Submit); err != nil {
					return htools.Content{}, err
				}
				return text("Typed %d character(s) into %s.%s", len([]rune(in.Text)), describe(in.Ref, in.X, in.Y), delivered), nil
			}),
		define(s, browser.ToolPressKey, "Press a key (such as Enter, Escape or ArrowDown) in a tab.",
			func(ctx context.Context, b browser.Browser, in PressKeyIn, _ htools.Run) (htools.Content, error) {
				if err := b.PressKey(ctx, in.Tab, in.Key); err != nil {
					return htools.Content{}, err
				}
				return text("Pressed %s.%s", in.Key, delivered), nil
			}),
		define(s, browser.ToolScroll, "Scroll the page, or an element or point, by dx and dy pixels.",
			func(ctx context.Context, b browser.Browser, in ScrollIn, _ htools.Run) (htools.Content, error) {
				if err := b.Scroll(ctx, in.Tab, browser.Target{Ref: in.Ref, X: in.X, Y: in.Y}, in.DX, in.DY); err != nil {
					return htools.Content{}, err
				}
				return text("Scrolled by (%d, %d).%s", in.DX, in.DY, delivered), nil
			}),
		define(s, browser.ToolWaitFor, "Wait until text appears in a tab (or, with gone, disappears); timeout_ms is at most 30000 (default 5000).",
			func(ctx context.Context, b browser.Browser, in WaitForIn, _ htools.Run) (htools.Content, error) {
				d := time.Duration(in.TimeoutMS) * time.Millisecond
				if d <= 0 {
					d = DefaultWait
				}
				if err := b.WaitFor(ctx, in.Tab, browser.Condition{Text: in.Text, Gone: in.Gone, Timeout: min(d, MaxWait)}); err != nil {
					return htools.Content{}, err
				}
				return text("The condition on %q held.", in.Text), nil
			}),
	}
}

// Snapshot is browser_snapshot on run's session's browser.
func (s *Set) Snapshot(ctx context.Context, in SnapshotIn, run htools.Run) (htools.Content, error) {
	return use(ctx, s, in, run, snapshot)
}

// TruncatedNotice ends a snapshot cut at the node bound, so that the model does
// not take an element missing from it to be absent from the page.
const TruncatedNotice = "(truncated: the page has more than this snapshot holds; scroll and snapshot again to see the rest)"

func snapshot(ctx context.Context, b browser.Browser, in SnapshotIn, _ htools.Run) (htools.Content, error) {
	sn, err := b.Snapshot(ctx, in.Tab, browser.SnapshotOptions{})
	if err != nil {
		return htools.Content{}, err
	}
	cut := ""
	if sn.Truncated {
		cut = "\n" + TruncatedNotice
	}
	return text("Tab %s, %s (%q):\n%s\nRefs: %s%s", sn.Page.Tab, sn.Page.URL, sn.Page.Title, sn.Text, strings.Join(sn.Refs, ", "), cut), nil
}

// Screenshot is browser_screenshot on run's session's browser.
func (s *Set) Screenshot(ctx context.Context, in ScreenshotIn, run htools.Run) (htools.Content, error) {
	return use(ctx, s, in, run, s.shot)
}

// shot keeps the image as an attachment, admitted within the step's model's
// image budget, and returns it as an image part.
func (s *Set) shot(ctx context.Context, b browser.Browser, in ScreenshotIn, run htools.Run) (htools.Content, error) {
	budget, ok := s.imageBudget(run)
	if !ok {
		return htools.Content{}, herr.New(invalid,
			"browser_screenshot returns an image and this conversation's model does not accept image input; use browser_snapshot")
	}
	var store *attachments.Store
	if s.o.Store != nil {
		store, ok = s.o.Store()
	}
	if !ok || store == nil {
		return htools.Content{}, browser.Unavailable("no attachment store is mounted to keep screenshots")
	}
	img, err := b.Screenshot(ctx, in.Tab, browser.ShotOptions{FullPage: in.FullPage})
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
			"the screenshot is %d bytes as an image, over this model's %d; take it without full_page, or use browser_snapshot", len(a.Data), budget.MaxBytes)
	}
	ir, err := store.SaveAdmitted(ctx, "browser-screenshot.png", a)
	if err != nil {
		return htools.Content{}, err
	}
	return htools.Content{Parts: []vocab.Part{
		vocab.TextPart(fmt.Sprintf("Screenshot (%dx%d).", ir.Width, ir.Height)),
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

// Component is browser.tools: the nine tools on the tool registry. The browser
// service, the attachment store and the model catalogue are looked up at each
// call; with no browser service the tools answer browser/unavailable.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	reg, err := htools.Key.Get(ctx)
	if err != nil {
		return err
	}
	set := New(Options{
		Service: func() (browser.Service, bool) { return browser.Key.Lookup(ctx) },
		Store:   func() (*attachments.Store, bool) { return attachments.Key.Lookup(ctx) },
		Catalogue: func() *llm.Catalogue {
			c, _ := llm.CatalogueKey.Lookup(ctx)
			return c
		},
	})
	for _, d := range set.Declarations() {
		if _, err := reg.Register(ctx, d); err != nil {
			return err
		}
	}
	return nil
}, cordis.WithInject(htools.Key.Name()))

// Item is the browser.tools catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[cordis.None]()}
}
