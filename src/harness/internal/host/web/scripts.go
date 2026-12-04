package web

import (
	"context"
	"encoding/base64"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Script is one script a page loads (DH-D-UICORE-4, F-5): a classic page script
// (htmx, the stream script) when Specifier is "", else an ES module the import map
// names by Specifier, an island's tag. URL is a local path; Integrity is the
// sha384 subresource integrity of its bytes. The page policy admits each by that
// hash, and the import map carries the same value for each module. Library marks
// a vendored library module (ui/vendor) that other modules import by its npm
// package name: only then may Specifier be a scoped name such as
// "@lexical/utils"; an island's specifier stays a bare tag.
type Script struct {
	Specifier string
	URL       string
	Integrity string
	Library   bool
}

// packageName is an npm package name, optionally scoped: lowercase, no path
// beyond the one scope separator, no URL scheme.
var packageName = regexp.MustCompile(`^(?:@[a-z0-9][a-z0-9._~-]*/)?[a-z0-9][a-z0-9._~-]*$`)

// script is one registered Script and the Scripts call that added it.
type script struct {
	Script
	owner *scripts
}

// scripts is the identity of one Scripts call; it is not zero-size, so each
// call's pointer is distinct.
type scripts struct{ _ byte }

// Check is the static validation of one Script: a local URL, a sha384 integrity
// of 48 bytes and, for a module, a bare specifier. Scripts applies it, and so
// does a framed island's module, which its Frame route loads instead.
func (s Script) Check() error {
	switch {
	case !localPath(s.URL) || strings.ContainsAny(s.URL, " \t\"'<>"):
		return fmt.Errorf("script %q: URL %q is not a local path", s.Specifier, s.URL)
	case !validIntegrity(s.Integrity):
		return fmt.Errorf("script %s: integrity %q is not sha384-<base64 of 48 bytes>", s.URL, s.Integrity)
	case s.Library && !packageName.MatchString(s.Specifier):
		return fmt.Errorf("script %s: library specifier %q is not an npm package name", s.URL, s.Specifier)
	case !s.Library && s.Specifier != "" && strings.ContainsAny(s.Specifier, " \t\"'<>/:"):
		return fmt.Errorf("script %s: specifier %q is not a bare name", s.URL, s.Specifier)
	}
	return nil
}

func validIntegrity(v string) bool {
	b, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(v, "sha384-"))
	return strings.HasPrefix(v, "sha384-") && err == nil && len(b) == 48
}

// Scripts registers the scripts pages load as one effect of owner's fiber: the
// table is swapped with a page policy and import map composed from every
// registered script, so their hashes join the CSP and the modules join the import
// map in the same generation (M3-C-3). A call with an invalid script, or a
// specifier already registered, changes nothing. Disposing the effect, directly
// or by unloading owner, swaps them out again.
func (r *Routes) Scripts(owner *cordis.Context, list ...Script) (*cordis.EffectHandle, error) {
	if owner == nil {
		return nil, herr.New(ReasonInvalid, "scripts are registered as the effect of an owner")
	}
	if len(list) == 0 {
		return nil, herr.New(ReasonInvalid, "no script to register")
	}
	specs := map[string]bool{}
	urls := map[string]string{}
	label := make([]string, 0, len(list))
	for _, s := range list {
		if err := s.Check(); err != nil {
			return nil, herr.Newf(ReasonInvalid, "%v", err)
		}
		if s.Specifier != "" {
			if specs[s.Specifier] {
				return nil, herr.Newf(ReasonTaken, "module %q is declared twice", s.Specifier)
			}
			specs[s.Specifier] = true
		}
		if v, ok := urls[s.URL]; ok && v != s.Integrity {
			return nil, herr.Newf(ReasonTaken, "script %s is declared with integrity %s and %s", s.URL, v, s.Integrity)
		}
		urls[s.URL] = s.Integrity
		label = append(label, s.URL)
	}
	return owner.Effect("web scripts "+strings.Join(label, ","), func() (cordis.Disposer, error) {
		id := &scripts{}
		if err := r.swapScripts(func(cur []*script) ([]*script, error) {
			next := slices.Clone(cur)
			for _, s := range list {
				for _, c := range cur {
					switch {
					case s.Specifier != "" && c.Specifier == s.Specifier:
						return nil, herr.Newf(ReasonTaken, "module %q is already registered", s.Specifier)
					case c.URL == s.URL && c.Integrity != s.Integrity:
						// One URL has one integrity: the import map keys integrity
						// by URL, so a second value would leave the CSP and the map
						// naming different bytes.
						return nil, herr.Newf(ReasonTaken, "script %s is already registered with integrity %s", s.URL, c.Integrity)
					}
				}
				next = append(next, &script{Script: s, owner: id})
			}
			return next, nil
		}); err != nil {
			return nil, err
		}
		return func() error {
			return r.swapScripts(func(cur []*script) ([]*script, error) {
				return slices.DeleteFunc(slices.Clone(cur), func(c *script) bool { return c.owner == id }), nil
			})
		}, nil
	})
}

// swapScripts swaps in a table holding the current routes and edit's scripts.
func (r *Routes) swapScripts(edit func([]*script) ([]*script, error)) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	cur := r.table.Load()
	next, err := edit(cur.scripts)
	if err != nil {
		return err
	}
	t, err := build(cur.entries, next)
	if err != nil {
		return err
	}
	r.table.Store(t)
	return nil
}

// ImportMap is the import map of the current table, composed with Policy. It is
// immutable (ui.ImportMap), so its holder cannot change what the table draws.
func (r *Routes) ImportMap() ui.ImportMap { return r.table.Load().importMap }

// generationKey carries the table generation a request is dispatched over.
type generationKey struct{}

// ImportMapOf is the import map of the table generation the request of ctx was
// dispatched over: the one whose policy its response carries, so the page layout
// draws exactly the map its CSP admits. Outside a request it is empty.
func ImportMapOf(ctx context.Context) ui.ImportMap {
	if t, ok := ctx.Value(generationKey{}).(*table); ok {
		return t.importMap
	}
	return ui.ImportMap{}
}

// Check reports an entry of p outside the closed list of DH-ADR-API-9: what a
// framed island's policy is validated with before its Frame route declares it.
func (p FramePolicy) Check() error {
	for _, a := range p {
		if !slices.Contains(frameAdditions, a) {
			return fmt.Errorf("frame policy entry %q is not one of %q", a, frameAdditions)
		}
	}
	return nil
}
