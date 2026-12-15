// Package harnessdocs is the embedded harness-docs skill provider of the
// creator preset (DH-D-BUNDLE-10, C198; skill.harness-docs): one skill that
// tells the model how to write a plugin for this harness and attach it to its
// own session through plugin_manager. Its text is written for this project.
package harnessdocs

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"

	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Name is the provider's registration name and catalogue component name.
const Name = "skill.harness-docs"

// SkillName is the one skill's name.
const SkillName = "harness-docs"

//go:embed skills/*.md
var files embed.FS

var candidate = skill.Candidate{Name: SkillName,
	Description: "Write a plugin for this harness and attach it to the current session.",
	WhenToUse:   "The user asks to build, try or change a plugin, tool or extension of this harness."}

// Provider is the harness-docs skill provider.
type Provider struct{}

// Options are the options Provider registers under: embedded, so every other
// class shadows it.
func Options() skill.ProviderOptions {
	return skill.ProviderOptions{Name: Name, Class: skill.ClassEmbedded}
}

// List lists harness-docs; the model and the user may invoke it.
func (Provider) List(context.Context, skill.Lookup) (skill.Observation, error) {
	c := candidate
	c.ModelInvocable, c.UserInvocable = true, true
	return skill.Observation{Candidates: []skill.Candidate{c}}, nil
}

// Load is the embedded text of harness-docs.
func (Provider) Load(_ context.Context, _ skill.Lookup, c skill.Candidate) (skill.Body, error) {
	if c.Name != SkillName {
		return skill.Body{}, herr.Newf(skill.CodeNotFound, "skill %q: no such harness skill", c.Name)
	}
	data, err := files.ReadFile("skills/" + SkillName + ".md")
	if err != nil {
		return skill.Body{}, herr.Wrap(skill.CodeReadFailed, err, "skill "+SkillName)
	}
	sum := sha256.Sum256(data)
	return skill.Body{Text: string(data), Digest: hex.EncodeToString(sum[:]), Bytes: len(data)}, nil
}
