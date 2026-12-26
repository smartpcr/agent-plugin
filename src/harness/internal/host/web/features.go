package web

import (
	"slices"
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// AllowableFeatures are the features AllowFeature may grant: those a component
// of the UI asks the browser for itself, never one a frame could borrow.
var AllowableFeatures = []string{"microphone"}

// features counts the allowances held per feature; policy is
// permissionsPolicy with each held feature granted to the page's own origin.
type features struct {
	mu   sync.Mutex
	held map[string]int
}

func (f *features) policy() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := permissionsPolicy
	for name, n := range f.held {
		if n > 0 {
			p = strings.Replace(p, name+"=()", name+"=(self)", 1)
		}
	}
	return p
}

func (f *features) hold(name string, d int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.held == nil {
		f.held = map[string]int{}
	}
	f.held[name] += d
}

// AllowFeature grants name (one of AllowableFeatures) to the UI's own origin in
// every answer's Permissions-Policy, as the effect of owner: the allowance is
// gone when owner unloads, and the feature is denied again once no owner
// holds it (x-cua-browser-voice.md DH-D-XCUA-5: x.voice-input's microphone).
// Frames never get it: the allowance is "(self)".
func (r *Routes) AllowFeature(owner *cordis.Context, name string) (*cordis.EffectHandle, error) {
	if owner == nil {
		return nil, herr.New(ReasonInvalid, "a feature is allowed as the effect of an owner")
	}
	if !slices.Contains(AllowableFeatures, name) {
		return nil, herr.Newf(ReasonInvalid, "the feature %q cannot be allowed", name)
	}
	return owner.Effect("web feature "+name, func() (cordis.Disposer, error) {
		r.features.hold(name, 1)
		return func() error { r.features.hold(name, -1); return nil }, nil
	})
}
