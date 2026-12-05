package settings

import (
	"context"
	"html/template"
	"strconv"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
)

// The skills section (DH-D-UISET-9, C106): for each running session, the
// skills its working directory resolves to through the skill registry, each
// with its source (class and provider); then what is not usable and why: a
// skill shadowed by a higher class of the same name, one turned off in
// settings, and a definition a provider refused. It is read-only: a per-skill
// switch is open (ui-settings-plugins.md §9).

// SkillsRegion is the section's element.
const SkillsRegion = "settings-skills"

type skillRow struct {
	Session, Name, Description, Class, Provider string
	// Key ends the row's element id: state and name, or for a refused
	// definition, whose name need not be a valid id, its position.
	Key string
	// State is "ok", "shadowed", "disabled" or "skipped"; ShadowedBy and
	// Reason say why a skill that is not ok is unusable.
	State, ShadowedBy, Reason string
}

type skillSource struct {
	Name, Class, State, Error string
}

type skillSession struct {
	ID, Dir, Problem string
	Skills           []skillRow
	Unusable         []skillRow
	Sources          []skillSource
	Incomplete       bool
}

type skillsData struct {
	ID       string
	Off      bool
	Sessions []skillSession
}

var skillsView = ui.Register[skillsData]("settings.skills", template.Must(views.Parse(
	`{{define "settings.skill"}}<li id="skill-{{.Session}}-{{.Key}}" data-skill="{{.Name}}" data-class="{{.Class}}" data-provider="{{.Provider}}" data-state="{{.State}}">`+
		`<code>{{.Name}}</code> {{t "settings.skills.source"}} {{if .Class}}<code>{{.Class}}</code> · {{end}}<code>{{.Provider}}</code>`+
		`{{if .Description}} <span class="settings-help">{{.Description}}</span>{{end}}`+
		`{{if eq .State "shadowed"}} · {{t "settings.skills.shadowed" .ShadowedBy}}{{else if eq .State "disabled"}} · {{t "settings.skills.disabled"}}`+
		`{{else if eq .State "skipped"}} · {{t "settings.skills.skipped"}}: {{.Reason}}{{end}}</li>{{end}}`+
		`{{define "settings.skills"}}<div class="settings-skills" id="{{.ID}}">`+
		`{{if .Off}}<p class="settings-none" id="skills-off">{{t "settings.skills.off"}}</p>{{else}}`+
		`{{range $s := .Sessions}}<section class="settings-card" id="skills-{{.ID}}" data-session="{{.ID}}" aria-labelledby="skills-{{.ID}}-title">`+
		`<h2 id="skills-{{.ID}}-title"><code>{{.ID}}</code>{{if .Dir}} <small>{{.Dir}}</small>{{end}}</h2>`+
		`{{if .Problem}}<p class="settings-note" role="alert" id="skills-{{.ID}}-problem">{{.Problem}}</p>{{else}}`+
		`{{if .Incomplete}}<p class="settings-note" id="skills-{{.ID}}-incomplete">{{t "settings.skills.incomplete"}}</p>{{end}}`+
		`<ul role="list" id="skills-{{.ID}}-list">{{range .Skills}}{{template "settings.skill" .}}{{else}}<li id="skills-{{$s.ID}}-none">{{t "settings.skills.none"}}</li>{{end}}`+
		`{{range .Unusable}}{{template "settings.skill" .}}{{end}}</ul>`+
		`<p class="settings-help" id="skills-{{.ID}}-sources">{{t "settings.skills.providers"}}{{range .Sources}} <code data-source="{{.Name}}" data-state="{{.State}}">{{.Name}}</code> <small>{{.Class}} · {{.State}}{{if .Error}} {{.Error}}{{end}}</small>{{end}}</p>{{end}}</section>`+
		`{{else}}<p class="settings-none" id="skills-sessions-none">{{t "settings.permissions.sessions.none"}}</p>{{end}}{{end}}</div>{{end}}`)))

// SkillCards draws the skills section for env over d.
func SkillCards(ctx context.Context, env ui.Req, d Deps) (ui.SafeHTML, error) {
	return skillsView.HTML(env, d.skills(ctx))
}

func (d Deps) skills(ctx context.Context) skillsData {
	s := skillsData{ID: SkillsRegion, Off: true}
	if d.Skills == nil {
		return s
	}
	reg, ok := d.Skills()
	if !ok || reg == nil {
		return s
	}
	s.Off = false
	for _, ref := range d.agents() {
		s.Sessions = append(s.Sessions, d.sessionSkills(ctx, reg, ref))
	}
	return s
}

func (d Deps) sessionSkills(ctx context.Context, reg skill.Registry, ref agent.Ref) skillSession {
	out := skillSession{ID: string(ref.Session)}
	if d.Folder != nil {
		dir, err := d.Folder(ctx, ref.Session)
		if err != nil {
			out.Problem = err.Error()
			return out
		}
		out.Dir = dir
	}
	cat, err := reg.Snapshot(ctx, skill.View{Dir: out.Dir})
	if err != nil {
		out.Problem = err.Error()
		return out
	}
	out.Incomplete = cat.Incomplete
	for _, e := range cat.Entries {
		out.Skills = append(out.Skills, row(out.ID, e, "ok"))
	}
	for _, e := range cat.Shadowed {
		r := row(out.ID, e, "shadowed")
		r.ShadowedBy = string(e.ShadowedBy)
		out.Unusable = append(out.Unusable, r)
	}
	for _, e := range cat.Disabled {
		out.Unusable = append(out.Unusable, row(out.ID, e, "disabled"))
	}
	for i, sk := range cat.Skipped {
		out.Unusable = append(out.Unusable, skillRow{Session: out.ID, Name: sk.Name, Provider: sk.Provider, State: "skipped", Reason: sk.Reason,
			Key: "skipped-" + strconv.Itoa(i)})
	}
	for _, p := range cat.Providers {
		out.Sources = append(out.Sources, skillSource{Name: p.Name, Class: string(p.Class), State: p.State, Error: p.Error})
	}
	return out
}

func row(sid string, e skill.Entry, state string) skillRow {
	return skillRow{Session: sid, Name: e.Name, Description: e.Description, Class: string(e.Class), Provider: e.Provider, State: state,
		Key: state + "-" + e.Name}
}
