package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/proto"
)

// SkillProvider is the skill registry name of plugin id's skills: plugin:<id>,
// the source a catalogue entry names (H-12, DH-D-EXT-5).
func SkillProvider(id plugin.ID) string { return OriginPrefix + string(id) }

// skills is one running generation's skills (skills.provide) as a skill
// provider of class plugin: the session's listing, each body read through
// skills/read. The bridge registers it while the generation runs.
type skills struct {
	id   plugin.ID
	sess *proto.Session
}

// List implements skill.Provider: a name that is not a skill name is skipped.
func (s skills) List(context.Context, skill.Lookup) (skill.Observation, error) {
	var o skill.Observation
	for _, k := range s.sess.Skills() {
		if !skill.ValidName(k.Name) {
			o.Skipped = append(o.Skipped, skill.Skipped{Name: k.Name, Reason: "not a skill name", Provider: SkillProvider(s.id)})
			continue
		}
		desc := k.Description
		if desc == "" {
			desc = fmt.Sprintf("Skill %s of plugin %s.", k.Name, s.id)
		}
		o.Candidates = append(o.Candidates, skill.Candidate{Name: k.Name, Description: desc, ModelInvocable: true, UserInvocable: true})
	}
	return o, nil
}

// Load implements skill.Provider through skills/read.
func (s skills) Load(ctx context.Context, _ skill.Lookup, c skill.Candidate) (skill.Body, error) {
	var r proto.SkillsReadResult
	if err := s.sess.Call(ctx, plugin.MethodSkillsRead, proto.SkillsReadParams{Name: c.Name}, &r); err != nil {
		return skill.Body{}, herr.Newf(skill.CodeReadFailed, "skill %q of plugin %s: %v", c.Name, s.id, err)
	}
	sum := sha256.Sum256([]byte(r.Text))
	return skill.Body{Text: r.Text, Digest: hex.EncodeToString(sum[:]), Bytes: len(r.Text)}, nil
}
