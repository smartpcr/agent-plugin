// Package office is the embedded Office skill provider of DH-D-CONTEXT-8
// (skill.office, context-compaction-skill.md §6.1). Its four skills, a router
// and three authoring guides, name the office tools of DH-D-MEDIA-4; their
// text is written for this project, not copied (DH-ADR-CONTEXT-7). Step 36.5
// ships them, closing H-11.
package office

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"

	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Name is the provider's registration name.
const Name = "skill.office"

//go:embed skills/*.md
var files embed.FS

// skills are the embedded skills in catalogue order; each body is
// skills/<name>.md.
var skills = []skill.Candidate{
	{Name: "office",
		Description: "Look at, convert and recalculate Word, Excel, PowerPoint, OpenDocument and PDF files.",
		WhenToUse:   "A task reads, checks or hands over an office document or a PDF."},
	{Name: "office-docx",
		Description: "Edit Word documents (.docx) with a script and check the result.",
		WhenToUse:   "A task creates or changes a .docx file."},
	{Name: "office-xlsx",
		Description: "Edit spreadsheets (.xlsx) with a script, keep formulas live and recalculate.",
		WhenToUse:   "A task creates or changes a .xlsx workbook."},
	{Name: "office-pptx",
		Description: "Edit presentations (.pptx) with a script and check every changed slide.",
		WhenToUse:   "A task creates or changes a .pptx presentation."},
}

// Provider is the Office skill provider.
type Provider struct{}

// Options are the options Provider registers under: embedded, so every other
// class shadows it.
func Options() skill.ProviderOptions {
	return skill.ProviderOptions{Name: Name, Class: skill.ClassEmbedded}
}

// List lists the four Office skills; the model and the user may invoke each.
func (Provider) List(context.Context, skill.Lookup) (skill.Observation, error) {
	o := skill.Observation{}
	for _, c := range skills {
		c.ModelInvocable, c.UserInvocable = true, true
		o.Candidates = append(o.Candidates, c)
	}
	return o, nil
}

// Load is the embedded text of the skill c names.
func (Provider) Load(_ context.Context, _ skill.Lookup, c skill.Candidate) (skill.Body, error) {
	for _, k := range skills {
		if k.Name != c.Name {
			continue
		}
		data, err := files.ReadFile("skills/" + k.Name + ".md")
		if err != nil {
			return skill.Body{}, herr.Wrap(skill.CodeReadFailed, err, "skill "+k.Name)
		}
		sum := sha256.Sum256(data)
		return skill.Body{Text: string(data), Digest: hex.EncodeToString(sum[:]), Bytes: len(data)}, nil
	}
	return skill.Body{}, herr.Newf(skill.CodeNotFound, "skill %q: no such Office skill", c.Name)
}
