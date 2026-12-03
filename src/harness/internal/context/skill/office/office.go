// Package office is the embedded Office skill provider of DH-D-CONTEXT-8
// (skill.office, context-compaction-skill.md §6.1). Its four skills name the
// office tools of DH-D-MEDIA-4 and their text is written for this project; it
// ships at step 36.5. Until then the seam exists and lists nothing (held open
// as H-11).
package office

import (
	"context"

	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Name is the provider's registration name.
const Name = "skill.office"

// Provider is the Office skill provider.
type Provider struct{}

// Options are the options Provider registers under: embedded, so every other
// class shadows it.
func Options() skill.ProviderOptions {
	return skill.ProviderOptions{Name: Name, Class: skill.ClassEmbedded}
}

// List lists nothing until the Office skills ship (H-11).
func (Provider) List(context.Context, skill.Lookup) (skill.Observation, error) {
	return skill.Observation{}, nil
}

// Load finds nothing until the Office skills ship (H-11).
func (Provider) Load(_ context.Context, _ skill.Lookup, c skill.Candidate) (skill.Body, error) {
	return skill.Body{}, herr.Newf(skill.CodeNotFound, "skill %q: the Office skills are not available yet", c.Name)
}
