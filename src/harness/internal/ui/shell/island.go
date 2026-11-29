package shell

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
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
// is a framed island's additions to the page policy (its Frame route declares the
// same); empty for an island drawn in the page. Fallback is the server-rendered
// content the element holds, so the page works without the module (M3-C-4); it is
// required.
type Island struct {
	Tag        string
	Module     Module
	Stylesheet string
	Policy     web.FramePolicy
	Fallback   func(ctx context.Context, rq ui.Req, s Scope) (ui.SafeHTML, error)
}

// Placed is one registered island and the fiber whose effect registered it.
type Placed struct {
	Island
	Owner *cordis.Fiber
}

// PageScripts are the classic scripts every full page loads: htmx and the stream
// script with the island loader. Component registers them on the route table so
// the page policy admits their hashes.
func PageScripts() []web.Script {
	return []web.Script{
		{URL: assets.URL(assets.HTMX), Integrity: assets.Integrity(assets.HTMX)},
		{URL: assets.URL(assets.Stream), Integrity: assets.Integrity(assets.Stream)},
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
	if is.Module.URL == "" || is.Module.Integrity == "" {
		errs = append(errs, fmt.Errorf("shell: island %q has no module URL or integrity", is.Tag))
	}
	if is.Stylesheet != "" && (!strings.HasPrefix(is.Stylesheet, "/") || strings.HasPrefix(is.Stylesheet, "//")) {
		errs = append(errs, fmt.Errorf("shell: island %q: stylesheet %q is not a local path", is.Tag, is.Stylesheet))
	}
	if err := is.Policy.Check(); err != nil {
		errs = append(errs, fmt.Errorf("shell: island %q: %w", is.Tag, err))
	}
	return errors.Join(errs...)
}

// AddIsland registers is as effects of owner: its module joins the route table's
// import map and page policy in one swap, then the shell draws it. Unloading owner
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
	mod, err := s.routes.Scripts(owner, web.Script{Specifier: is.Tag, URL: is.Module.URL, Integrity: is.Module.Integrity})
	if err != nil {
		return err
	}
	is.Policy = slices.Clone(is.Policy)
	_, err = owner.Effect("island "+is.Tag, func() (cordis.Disposer, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if _, ok := s.islands[is.Tag]; ok {
			return nil, fmt.Errorf("shell: island %q is already registered", is.Tag)
		}
		p := &Placed{Island: is, Owner: owner.Fiber()}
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

func (s *shell) Islands() []Placed {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Placed, 0, len(s.islands))
	for _, p := range s.islands {
		out = append(out, *p)
	}
	slices.SortFunc(out, func(a, b Placed) int { return strings.Compare(a.Tag, b.Tag) })
	return out
}

// RenderIsland draws island tag for sc: the custom element holding its fallback,
// marked data-island for the loader. An island not registered draws nothing; a
// fallback that fails or panics draws the unavailable notice inside the element.
func (s *shell) RenderIsland(ctx context.Context, rq ui.Req, tag string, sc Scope) (out ui.SafeHTML) {
	s.mu.Lock()
	p, ok := s.islands[tag]
	s.mu.Unlock()
	if !ok {
		return ui.SafeHTML{}
	}
	fallback := func() (h ui.SafeHTML) {
		defer func() {
			if v := recover(); v != nil {
				s.log("shell: island %q fallback panicked: %v", tag, v)
				h, _ = unavailableView.HTML(rq, tag)
			}
		}()
		h, err := p.Fallback(ctx, rq, sc)
		if err != nil {
			s.log("shell: island %q fallback failed: %v", tag, err)
			h, _ = unavailableView.HTML(rq, tag)
		}
		return h
	}()
	attrs := []ui.Attr{{Name: "data-island", Value: ""}}
	if p.Stylesheet != "" {
		attrs = append(attrs, ui.Attr{Name: "data-stylesheet", Value: p.Stylesheet})
	}
	h, err := ui.CustomElement(tag, attrs, fallback)
	if err != nil {
		// Unreachable: AddIsland checked the tag.
		return fallback
	}
	return h
}
