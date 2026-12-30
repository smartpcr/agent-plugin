//go:build scenario

package web

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// laneS48Skill is a project skill's SKILL.md: its description, then a body
// holding body.
func laneS48Skill(desc, body string) string {
	return "---\ndescription: " + desc + "\n---\n# Lane skill\n" + body + "\n"
}

// TestLaneS48WorkspaceSkill is DH-E-UISET-6's skill clauses on the standard
// preset with its skill tool: a project skill written into the workspace
// (.dsh/skills/laneskill/SKILL.md) is listed in Settings > Skills for the
// running session; the model invoking it (the skill tool) shows the loaded
// text in the call's card; a disk edit of its description shows on a later
// visit; once the file is deleted the list omits it and the card still holds,
// unchanged, the text it loaded. No tripwire fires.
func TestLaneS48WorkspaceSkill(t *testing.T) {
	besideAnother(t)
	const answer = "The lane loaded its skill."
	// skill.tool is a child of the shipped standard preset the web profile
	// keeps optional until the shipped presets layer lands (optional.yml);
	// the edit mounts it, as standard.yml declares it.
	edits := "- id: preset.standard\n  merge:\n    children:\n      skill.tool: {}\n"
	var dir string
	seed := func(t *testing.T, _, wd string) {
		dir = filepath.Join(wd, ".dsh", "skills", "laneskill")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(laneS48Skill("Lane skill, first words.", "LANE-SKILL-BODY-ONE")), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r := startLaneEdits(t, "", edits, seed, nil, laneToolUse("m1", "c1", "skill", map[string]string{"name": "laneskill"}), laneText("m2", answer))
	file := filepath.Join(dir, "SKILL.md")
	row := `document.querySelector('#skills-` + laneSession + `-list li[data-skill="laneskill"]')`
	// The Skills section is drawn per visit from the catalogue, whose
	// filesystem listing is reread once its cache ages out: a change on disk
	// shows on a later visit. The page fetches the section until what it
	// draws shows what is looked for (a fetch opens no attention stream, so
	// the host's reconnect burst is not spent), then visits it once.
	settings := func(what, expr string) {
		t.Helper()
		list := `!!document.querySelector('#skills-` + laneSession + `-list')`
		fetched := `fetch('/settings?section=skills', {credentials: 'same-origin'}).then((x) => x.text()).then((h) => ((document) => ` + list + ` && (` + expr + `))(new DOMParser().parseFromString(h, 'text/html')), () => false)`
		look, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		if scenario.Poll(look, func() bool {
			ok, err := scenario.Eval[bool](r.b, fetched)
			return err == nil && ok
		}) != nil {
			got, _ := scenario.Eval[string](r.b, `fetch('/settings?section=skills', {credentials: 'same-origin'}).then((x) => x.text()).then((h) => new DOMParser().parseFromString(h, 'text/html').querySelector('#skills-`+laneSession+`-list')?.outerHTML || h)`)
			t.Fatalf("no draw of the Skills section showed %s: %s", what, got)
		}
		if err := r.b.Navigate(r.proxy.URL() + "/settings?section=skills"); err != nil {
			t.Fatal(err)
		}
		r.waitFor(t, what+" in the Skills section", laneReady+list+` && (`+expr+`)`)
	}
	// The section lists the sessions whose agent runs: the lane's once its
	// first turn ran.
	r.open(t)
	r.send(t, "Load the lane skill.")
	r.waitFor(t, "the turn that invoked the skill", shows(answer)+` && `+idle)
	// The skill call's output loads when its card's Output is opened.
	out := `document.querySelector('.tc[data-call="c1"] details.tc-output')`
	card := func(what string) string {
		t.Helper()
		if ok, err := scenario.Eval[bool](r.b, `(() => { const d = `+out+`; if (!d) return false; d.open = true; return true; })()`); err != nil || !ok {
			t.Fatalf("open the skill call's output (%v)", err)
		}
		r.waitFor(t, what, `(`+out+`?.querySelector('.tc-lazy')?.textContent || '').includes('LANE-SKILL-BODY-ONE')`)
		text, err := scenario.Eval[string](r.b, out+`.querySelector('.tc-lazy').textContent`)
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	loaded := card("the skill's loaded text in its card")
	if !strings.Contains(loaded, `name="laneskill" class="project"`) {
		t.Errorf("the card does not name the project skill: %q", loaded)
	}
	settings("the workspace skill listed for the session", `!!`+row+` && `+row+`.dataset.class === 'project' && `+row+`.textContent.includes('Lane skill, first words.')`)

	if err := os.WriteFile(file, []byte(laneS48Skill("Lane skill, edited on disk.", "LANE-SKILL-BODY-TWO")), 0o600); err != nil {
		t.Fatal(err)
	}
	settings("the disk edit in the list", `!!`+row+` && `+row+`.textContent.includes('Lane skill, edited on disk.')`)

	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	settings("the deleted skill gone from the list", `!`+row)

	r.open(t)
	r.waitFor(t, "the transcript after the deletion", shows(answer))
	if after := card("the skill's card after the deletion"); after != loaded {
		t.Errorf("the skill's card changed after the deletion:\nbefore %q\nafter  %q", loaded, after)
	}
	if w := r.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}
