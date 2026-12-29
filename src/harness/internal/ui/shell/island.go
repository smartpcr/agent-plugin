package shell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
)

// Module is an island's ES module: the local URL it is served from and the sha384
// integrity of its bytes (ui.Integrity).
type Module struct {
	URL, Integrity string
}

// AssetModule is the module of the ui/assets file p.
func AssetModule(p string) Module { return Module{URL: assets.URL(p), Integrity: assets.Integrity(p)} }

// Island is a small browser widget (DH-D-UICORE-4, C68): a custom element Tag
// whose class is the default export of Module, loaded only when the element is
// shown. Stylesheet is a local URL the loader adds with it, "" for none. Policy
// is a framed island's additions to the page policy, entries of A19's closed list;
// empty for an island drawn in the page. A framed island is served only by its
// own Frame route, GET /ui/frames/<tag> (ui.frame.<tag>), whose document carries
// the policy with the module, the stylesheet and the frame loader; its module
// never joins the page's import map or policy, so the page's policy is not
// widened. Fallback is the server-rendered content the element holds, so the
// page works without the module (M3-C-4); it is required.
type Island struct {
	Tag        string
	Module     Module
	Stylesheet string
	Policy     web.FramePolicy
	Fallback   func(ctx context.Context, rq ui.Req, s Scope) (ui.SafeHTML, error)
}

// PlacedIsland is one registered island and the fiber whose effect registered it.
type PlacedIsland struct {
	Island
	Owner *cordis.Fiber
}

// PageScripts are the classic scripts every full page loads: htmx and the stream
// script with the island loader, and the page state script. Component registers
// them on the route table so the page policy admits their hashes.
func PageScripts() []web.Script {
	return []web.Script{
		{URL: assets.URL(assets.HTMX), Integrity: assets.Integrity(assets.HTMX)},
		{URL: assets.URL(assets.Stream), Integrity: assets.Integrity(assets.Stream)},
		{URL: assets.URL(assets.PageState), Integrity: assets.Integrity(assets.PageState)},
	}
}

// check is the static validation of an island.
func (is Island) check() error {
	var errs []error
	if _, err := ui.CustomElement(is.Tag, nil, ui.SafeHTML{}); err != nil {
		errs = append(errs, err)
	}
	if is.Fallback == nil {
		errs = append(errs, fmt.Errorf("shell: island %q has no fallback", is.Tag))
	}
	// Framed or not, the module meets the page scripts' rule.
	if err := (web.Script{Specifier: is.Tag, URL: is.Module.URL, Integrity: is.Module.Integrity}).Check(); err != nil {
		errs = append(errs, fmt.Errorf("shell: island %q: %w", is.Tag, err))
	}
	if is.Stylesheet != "" && (!strings.HasPrefix(is.Stylesheet, "/") || strings.HasPrefix(is.Stylesheet, "//")) {
		errs = append(errs, fmt.Errorf("shell: island %q: stylesheet %q is not a local path", is.Tag, is.Stylesheet))
	}
	if err := is.Policy.Check(); err != nil {
		errs = append(errs, fmt.Errorf("shell: island %q: %w", is.Tag, err))
	}
	return errors.Join(errs...)
}

// framed reports whether is runs in a frame of its own.
func (is Island) framed() bool { return len(is.Policy) > 0 }

// FramePath is the path of the Frame route of the framed island tag.
func FramePath(tag string) string { return "/ui/frames/" + tag }

// AddIsland registers is as effects of owner: an unframed island's module joins
// the route table's import map and page policy in one swap, a framed island's
// Frame route is added with its policy, then the shell draws it. Unloading owner
// removes both, so the next page has neither its hash nor its fallback (F8).
func (s *shell) AddIsland(owner *cordis.Context, is Island) error {
	if err := is.check(); err != nil {
		return err
	}
	if s.routes == nil {
		return fmt.Errorf("shell: island %q needs the route table (WithRoutes)", is.Tag)
	}
	s.mu.Lock()
	_, taken := s.islands[is.Tag]
	s.mu.Unlock()
	if taken {
		return fmt.Errorf("shell: island %q is already registered", is.Tag)
	}
	is.Policy = slices.Clone(is.Policy)
	var mod *cordis.EffectHandle
	var err error
	if is.framed() {
		mod, err = s.routes.Handle(owner, web.Route{
			Name: "ui.frame." + is.Tag, Method: http.MethodGet, Pattern: FramePath(is.Tag),
			Access: access.Admitted(), Kind: web.Frame, Policy: is.Policy, Handle: s.frame(is.Tag),
		})
	} else {
		mod, err = s.routes.Scripts(owner, web.Script{Specifier: is.Tag, URL: is.Module.URL, Integrity: is.Module.Integrity})
	}
	if err != nil {
		return err
	}
	_, err = owner.Effect("island "+is.Tag, func() (cordis.Disposer, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if _, ok := s.islands[is.Tag]; ok {
			return nil, fmt.Errorf("shell: island %q is already registered", is.Tag)
		}
		p := &PlacedIsland{Island: is, Owner: owner.Fiber()}
		s.islands[is.Tag] = p
		s.bumpLocked()
		return func() error {
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.islands[is.Tag] == p {
				delete(s.islands, is.Tag)
				s.bumpLocked()
			}
			return nil
		}, nil
	})
	if err != nil {
		mod.Dispose()
	}
	return err
}

func (s *shell) Islands() []PlacedIsland {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]PlacedIsland, 0, len(s.islands))
	for _, p := range s.islands {
		out = append(out, *p)
	}
	slices.SortFunc(out, func(a, b PlacedIsland) int { return strings.Compare(a.Tag, b.Tag) })
	return out
}

// RenderIsland draws island tag for sc: the custom element holding its fallback,
// marked data-island for the loader. A framed island also carries data-frame,
// its Frame route, and data-init, sc's session, key and data as JSON: the
// instance's initialization, which the loader sends the frame in its init
// message, so the frame URL is the same for every instance. An island not
// registered draws nothing; a fallback that fails or panics draws the
// unavailable notice inside the element, and a framed island whose scope does
// not encode draws its fallback alone.
func (s *shell) RenderIsland(ctx context.Context, rq ui.Req, tag string, sc Scope) ui.SafeHTML {
	s.mu.Lock()
	p, ok := s.islands[tag]
	s.mu.Unlock()
	if !ok {
		return ui.SafeHTML{}
	}
	attrs := []ui.Attr{{Name: "data-island", Value: ""}}
	switch {
	case p.framed():
		init, err := json.Marshal(frameInit{Session: sc.Session, Key: sc.Key, Data: sc.Data})
		if err != nil {
			s.log("shell: island %q: scope does not encode, drawn without its frame: %v", tag, err)
			break
		}
		attrs = append(attrs, ui.Attr{Name: "data-frame", Value: FramePath(tag)}, ui.Attr{Name: "data-init", Value: string(init)})
	case p.Stylesheet != "":
		attrs = append(attrs, ui.Attr{Name: "data-stylesheet", Value: p.Stylesheet})
	}
	return s.element(ctx, rq, p, sc, attrs)
}

// frameInit is the initialization a framed island's instance sends its frame.
type frameInit struct {
	Session string `json:"session"`
	Key     string `json:"key"`
	Data    any    `json:"data"`
}

// element is p's custom element with attrs around its fallback for sc.
func (s *shell) element(ctx context.Context, rq ui.Req, p *PlacedIsland, sc Scope, attrs []ui.Attr) ui.SafeHTML {
	fallback := func() (h ui.SafeHTML) {
		defer func() {
			if v := recover(); v != nil {
				s.log("shell: island %q fallback panicked: %v", p.Tag, v)
				h, _ = unavailableView.HTML(rq, p.Tag)
			}
		}()
		h, err := p.Fallback(ctx, rq, sc)
		if err != nil {
			s.log("shell: island %q fallback failed: %v", p.Tag, err)
			h, _ = unavailableView.HTML(rq, p.Tag)
		}
		return h
	}()
	h, err := ui.CustomElement(p.Tag, attrs, fallback)
	if err != nil {
		// Unreachable: AddIsland checked the tag.
		return fallback
	}
	return h
}

// frameDoc is the data of a framed island's document.
type frameDoc struct {
	Env                     ui.Req
	Look                    Look
	Tag, Stylesheet         string
	Module, Integrity       string
	Loader, LoaderIntegrity string
	Element                 ui.SafeHTML
}

var frameView = ui.Register[frameDoc]("shell.frame", template.Must(ui.Template("shell.frame").Parse(
	`{{define "shell.frame"}}<!doctype html>
<html lang="{{.Env.Lang}}" dir="{{.Env.Dir}}" data-appearance="{{.Look.Scheme}}"{{with .Look.Size}} data-text-size="{{.}}"{{end}}{{with .Look.Font}} data-font="{{.}}"{{end}}>
<head><meta charset="utf-8"><meta name="color-scheme" content="{{.Look.ColorScheme}}"><title>{{.Tag}}</title>{{with .Stylesheet}}<link rel="stylesheet" href="{{.}}">{{end}}<link rel="modulepreload" href="{{.Module}}" integrity="{{.Integrity}}"><script src="{{.Loader}}" integrity="{{.LoaderIntegrity}}" defer></script></head>
<body>{{.Element.HTML}}</body>
</html>
{{end}}`)))

// frame is the handler of tag's Frame route: a minimal document holding the
// island's empty element, marked data-module for the frame loader, its
// stylesheet, its module preloaded with its integrity and the frame loader,
// served under the route's frame policy. It is the same for every instance: the
// instance's initialization arrives in the init message, and until the frame
// reports the module mounted the page shows the instance's own fallback.
func (s *shell) frame(tag string) func(*web.Request) web.Response {
	return func(rq *web.Request) web.Response {
		s.mu.Lock()
		p, ok := s.islands[tag]
		s.mu.Unlock()
		if !ok {
			return web.View(unavailableView, tag)
		}
		env := rq.Env()
		look := s.lookOf(rq.Context(), env)
		env.Theme = look.Scheme
		el, err := ui.CustomElement(tag, []ui.Attr{{Name: "data-island", Value: ""}, {Name: "data-module", Value: p.Module.URL}}, ui.SafeHTML{})
		if err != nil {
			// Unreachable: AddIsland checked the tag.
			return web.View(unavailableView, tag)
		}
		return web.View(frameView, frameDoc{
			Env: env, Look: look, Tag: tag, Stylesheet: p.Stylesheet, Module: p.Module.URL, Integrity: p.Module.Integrity,
			Loader: assets.URL(assets.Frame), LoaderIntegrity: assets.Integrity(assets.Frame), Element: el,
		})
	}
}
