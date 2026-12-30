//go:build scenario

package web

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	_ "time/tzdata"

	_ "modernc.org/sqlite"

	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/storage/home names the database file of the home the lane reads its session's log from
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/testkit/dshbin builds the release dsh the preset lock lane runs when no release candidate is named
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// laneS48ScheduleInsert mounts the schedule service of the release catalogue
// (optional.yml) the web profile's schedules page reads; it does not fire.
const laneS48ScheduleInsert = "    - id: jobs.schedule\n      name: jobs.schedule\n"

// laneS48MinimalInsert declares the shipped minimal preset
// (bundles/minimal.yml, agentpreset/presets/minimal.yml) beside the web
// profile's standard; its children's services are mounted by base and web.
const laneS48MinimalInsert = "    - id: preset.minimal\n      name: agent.preset\n      config:\n" +
	"        id: minimal\n        name: Minimal\n        description: A small, explicit capability set for an embedding program.\n" +
	"        children:\n" +
	"          persona:\n            component: agent.persona\n            config:\n" +
	"              prefix: '${{ env.DSH_SYSTEM_PROMPT ?? \"You are a helpful agent. Use the tools you have to do what you are asked.\" }}'\n" +
	"              complete: true\n              includeRuntimeContext: false\n" +
	"          fs.tools:\n            config:\n              tools: [read_image]\n" +
	"          shell:\n            component: shellexec.tools-persistent\n            config:\n" +
	"              backend: '${{ os == \"windows\" ? \"pwsh\" : \"bash\" }}'\n"

// laneGapZone is the first of a few zones whose next clock change after now
// is a spring gap from 02:00 to 03:00, and that change's local date. It scans
// the zone data the test links (the published transitions) hour by hour, so
// it shares no code with the product's preview.
func laneGapZone(t *testing.T, now time.Time) (zone, date string) {
	t.Helper()
	for _, name := range []string{"America/New_York", "Europe/Berlin", "Australia/Sydney"} {
		loc, err := time.LoadLocation(name)
		if err != nil {
			t.Fatalf("zone %s: %v", name, err)
		}
		at := now.Truncate(time.Hour)
		_, before := at.In(loc).Zone()
		for end := at.Add(366 * 24 * time.Hour); at.Before(end); at = at.Add(time.Hour) {
			_, off := at.Add(time.Hour).In(loc).Zone()
			if off == before {
				continue
			}
			if wall := at.Add(time.Hour).In(time.FixedZone("", before)); off-before == 3600 && wall.Hour() == 2 && wall.Minute() == 0 {
				return name, at.Add(time.Hour).In(loc).Format("2006-01-02")
			}
			break
		}
	}
	t.Fatalf("no zone among the lane's has a 02:00 spring gap as its next change after %s", now)
	return "", ""
}

// laneFill sets the named fields of the form matched by sel and is the
// expression's own check that every one took.
func laneFill(sel string, fields map[string]string) string {
	s, _ := json.Marshal(sel)
	f, _ := json.Marshal(fields)
	return `(() => { const f = document.querySelector(` + string(s) + `); const v = ` + string(f) + `;` +
		` for (const [k, x] of Object.entries(v)) { const el = f.elements[k]; el.value = x; el.dispatchEvent(new Event('input', {bubbles: true})); }` +
		` return Object.entries(v).every(([k, x]) => f.elements[k].value === x); })()`
}

// peer is a second Chrome signed in as the owner, as a person on another
// profile: it signs in with a launch link of its own (SignInAgain), so it is
// another browser session of the host, not a copy of r's. Its console is no
// tripwire: a refusal a step provokes on purpose lands there, not on the
// lane's own page.
func (r *laneRun) peer(t *testing.T, name string) *laneRun {
	return r.peerWithin(t, name, 10*time.Minute)
}

// peerWithin is peer whose browser lives at most life.
func (r *laneRun) peerWithin(t *testing.T, name string, life time.Duration) *laneRun {
	t.Helper()
	link := r.in.SignInAgain(t)
	c := scenario.OpenBrowserWithin(t, filepath.Join(t.TempDir(), "profile-"+name), life)
	if err := c.Navigate(r.proxy.URL() + strings.TrimPrefix(link, r.in.URL)); err != nil {
		t.Fatalf("signing in browser %s: %v", name, err)
	}
	return &laneRun{in: r.in, b: c, proxy: r.proxy, work: r.work, home: r.home, bin: r.bin}
}

// newSchedule opens "new schedule" on r's page and is the form's selector.
func (r *laneRun) newSchedule(t *testing.T) string {
	t.Helper()
	if err := r.b.Navigate(r.proxy.URL() + "/schedules/new"); err != nil {
		t.Fatalf("open new schedule: %v", err)
	}
	form := `#schedule-form form.ws-form`
	r.waitFor(t, "the new-schedule form", laneReady+`!!document.querySelector('`+form+` #schedule-save')`)
	return form
}

// TestLaneS48ScheduleForm is the editor half of DH-E-UIWORK-3 on the shipped
// schedules page: "daily 02:30" typed into "new schedule" in a zone whose
// next clock change is a spring gap previews a note naming the skipped date,
// the zone's published transition; then, from a second profile, an invalid
// cron expression saved shows its message at the timing fields, keeps the
// typed values and stores nothing. The gap schedule is then saved and opened
// in both windows; the first renames it, and the second's save from the
// revision it drew is refused with its typed prompt kept, the conflict shown
// and the form at the current revision, storing nothing of it. No tripwire
// fires on the lane's page.
func TestLaneS48ScheduleForm(t *testing.T) {
	besideAnother(t)
	r := startLaneWith(t, laneS48ScheduleInsert)
	form := r.newSchedule(t)

	zone, skipped := laneGapZone(t, time.Now())
	ok, err := scenario.Eval[bool](r.b, laneFill(form, map[string]string{
		"title": "lane standup", "prompt": "Summarise the lane.", "kind": "daily", "clock": "02:30", "zone": zone,
	}))
	if err != nil || !ok {
		t.Fatalf("type daily 02:30 in %s: %v %v", zone, ok, err)
	}
	if _, err := scenario.Eval[bool](r.b, `document.querySelector('`+form+`').elements['zone'].dispatchEvent(new Event('change', {bubbles: true}))`); err != nil {
		t.Fatalf("change the timing: %v", err)
	}
	want := "02:30 does not exist on " + skipped + ": that occurrence is skipped."
	wq, _ := json.Marshal(want)
	r.waitFor(t, "the preview's gap note for "+zone+" on "+skipped,
		`(() => { const n = document.querySelector('#schedule-preview p.ws-note[data-note="gap"]'); return !!n && n.textContent.trim() === `+string(wq)+` && document.querySelectorAll('#schedule-preview time').length > 0; })()`)

	p := r.peer(t, "B")
	pform := p.newSchedule(t)
	ok, err = scenario.Eval[bool](p.b, laneFill(pform, map[string]string{
		"title": "lane standup", "prompt": "Summarise the lane.", "kind": "cron", "expr": "61 * * * *",
	}))
	if err != nil || !ok {
		t.Fatalf("type the invalid rule: %v %v", ok, err)
	}
	// The button can sit below a small headless window, where a click at its
	// point lands nowhere; requestSubmit is the browser's own submit by it.
	if _, err := scenario.Eval[bool](p.b, `(() => { const b = document.querySelector('#schedule-save'); b.scrollIntoView(); b.form.requestSubmit(b); return true; })()`); err != nil {
		t.Fatalf("save: %v", err)
	}
	p.waitFor(t, "the invalid rule's message at the timing fields, the typed values kept",
		`(() => { const f = document.querySelector('`+pform+`'); const e = f?.querySelector('fieldset.ws-timing .ws-field-error'); return !!e && e.textContent.trim() !== '' && e.offsetParent !== null && f.elements['expr'].value === '61 * * * *' && f.elements['title'].value === 'lane standup'; })()`)
	if rows, err := scenario.Eval[float64](r.b, `(async () => { const html = await (await fetch('/schedules', {credentials: 'same-origin'})).text(); return new DOMParser().parseFromString(html, 'text/html').querySelectorAll('li.ws-row[data-schedule]').length; })()`); err != nil || rows != 0 {
		t.Errorf("schedules listed after the refused save: %v (%v), want none", rows, err)
	}

	// A stale save: the first window saves the gap schedule; both windows open
	// its editor; the first renames it; the second, still on the revision it
	// drew, saves another prompt. It is refused with what it typed kept and
	// the form moved to the current revision, and nothing of it is stored.
	save := func(c *laneRun) {
		t.Helper()
		if _, err := scenario.Eval[bool](c.b, `(() => { const b = document.querySelector('#schedule-save'); b.scrollIntoView(); b.form.requestSubmit(b); return true; })()`); err != nil {
			t.Fatalf("save: %v", err)
		}
	}
	save(r)
	r.waitFor(t, "the saved schedule listed", `location.pathname === '/schedules' && document.querySelectorAll('li.ws-row[data-schedule]').length === 1`)
	id, err := scenario.Eval[string](r.b, `document.querySelector('li.ws-row[data-schedule]').dataset.schedule`)
	if err != nil || id == "" {
		t.Fatalf("the saved schedule's id: %q (%v)", id, err)
	}
	edit := `#schedule-form form.ws-form[data-route="schedule.update"]`
	drawn := func(c *laneRun) string {
		t.Helper()
		if err := c.b.Navigate(c.proxy.URL() + "/schedules/" + id); err != nil {
			t.Fatalf("open the schedule's editor: %v", err)
		}
		c.waitFor(t, "the schedule's editor", laneReady+`!!document.querySelector('`+edit+` #schedule-save')`)
		rev, err := scenario.Eval[string](c.b, `document.querySelector('`+edit+`').elements['revision'].value`)
		if err != nil || rev == "" {
			t.Fatalf("the editor's revision: %q (%v)", rev, err)
		}
		return rev
	}
	drawnB := drawn(p)
	if drawnA := drawn(r); drawnA != drawnB {
		t.Fatalf("the two windows drew revisions %s and %s", drawnA, drawnB)
	}
	if ok, err := scenario.Eval[bool](r.b, laneFill(edit, map[string]string{"title": "lane standup, renamed"})); err != nil || !ok {
		t.Fatalf("rename: %v %v", ok, err)
	}
	save(r)
	r.waitFor(t, "the renamed schedule listed", `location.pathname === '/schedules' && [...document.querySelectorAll('li.ws-row a.ws-title')].some((a) => a.textContent === 'lane standup, renamed')`)
	if ok, err := scenario.Eval[bool](p.b, laneFill(edit, map[string]string{"prompt": "Summarise the lane twice."})); err != nil || !ok {
		t.Fatalf("type the second window's prompt: %v %v", ok, err)
	}
	save(p)
	p.waitFor(t, "the stale save refused with the typed prompt kept, at the current revision",
		`(() => { const c = document.querySelector('#schedule-form .ws-conflict'); const f = document.querySelector('`+edit+`');
  return !!c && c.offsetParent !== null && !!f && f.elements['prompt'].value === 'Summarise the lane twice.' && f.elements['title'].value === 'lane standup' && f.elements['revision'].value !== `+jsStr(drawnB)+`; })()`)
	stored, err := scenario.Eval[string](r.b, `(async () => { const html = await (await fetch('/schedules/`+id+`', {credentials: 'same-origin'})).text(); const f = new DOMParser().parseFromString(html, 'text/html').querySelector('`+edit+`'); return f ? f.elements['title'].value + ' | ' + f.elements['prompt'].value : ''; })()`)
	if err != nil || stored != "lane standup, renamed | Summarise the lane." {
		t.Errorf("the schedule after the stale save: %q (%v), want the first window's rename and the original prompt", stored, err)
	}
	if w := r.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}

// laneSelected is every agent-preset/selected record of the lane session's
// log, in order, read from the home's database read-only beside the running
// host.
func laneSelected(t *testing.T, root string) []struct{ Preset, Cause string } {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(home.New(root).DB())+"?mode=ro&_pragma=busy_timeout(2000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, `SELECT e.data FROM events e JOIN sessions s ON s.uid = e.session WHERE s.id = ? AND e.type = 'agent-preset/selected' ORDER BY e.seq`, laneSession)
	if err != nil {
		t.Fatalf("read the session's log: %v", err)
	}
	defer rows.Close()
	var out []struct{ Preset, Cause string }
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			t.Fatal(err)
		}
		var s struct {
			Preset string `json:"preset"`
			Cause  string `json:"cause"`
		}
		if err := json.Unmarshal([]byte(data), &s); err != nil {
			t.Fatalf("agent-preset/selected %q: %v", data, err)
		}
		out = append(out, struct{ Preset, Cause string }{s.Preset, s.Cause})
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// laneFirstTools is the names of the tool schemas of the first model request
// the replay logged into requests (000.json): every object of the request that
// has a name and a parameters schema, which is how a tool reaches the model.
func laneFirstTools(t *testing.T, requests string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(requests, "000.json"))
	if err != nil {
		t.Fatalf("the first logged request: %v", err)
	}
	var doc any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatalf("the first logged request: %v", err)
	}
	var names []string
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			if n, ok := v["name"].(string); ok {
				if _, ok := v["parameters"]; ok {
					names = append(names, n)
				}
			}
			for _, c := range v {
				walk(c)
			}
		case []any:
			for _, c := range v {
				walk(c)
			}
		}
	}
	walk(doc)
	slices.Sort(names)
	return names
}

// TestLaneS48PresetLock is the lock half of DH-E-UIWORK-5 on the shipped
// Agent preset section: a blank session picks minimal; its first turn locks
// the section to a read-only chip; a direct put of standard is refused 409
// agentpreset/locked; the session's log holds one agent-preset/selected with
// cause select, for minimal, and none after it. The first request the model
// was sent carries minimal's tool schemas alone. No tripwire fires on the
// lane's page. It runs on the release build.
func TestLaneS48PresetLock(t *testing.T) {
	const answer = "The lane answers on minimal."
	if os.Getenv(LaneBinEnv) == "" {
		// The testhook lane's layer inserts a top-level fs.tools, whose file
		// tools reach every preset through the global tool layer, so minimal
		// would be offered read, write, edit, apply_patch, glob and grep beside
		// its own children. The release web profile mounts fs.tools only as a
		// preset child, so the lane drives the release build, as the acceptance
		// does.
		t.Setenv(LaneBinEnv, dshbin.Path(t))
	}
	r := startLaneWith(t, laneS48MinimalInsert, laneText("m1", answer))
	r.dock(t)
	sec := `#preset-` + laneSession
	r.waitFor(t, "the Agent preset section, open, with minimal offered", `(() => { const s = document.querySelector('`+sec+`'); return !!s && s.dataset.locked === 'false' && !!s.querySelector('option[value="minimal"]:not([disabled])'); })()`)
	// Chosen and pressed in one evaluation: a redraw between the two would put
	// the old choice back and the press would send it.
	r.waitFor(t, "minimal chosen and used", lanePress(sec+`-use`, `document.querySelector('`+sec+`')?.dataset.preset === 'minimal'`, `(() => {
  const c = document.querySelector('`+sec+`-choice');
  if (document.querySelector('`+sec+`').dataset.locked !== 'false' || !b.form['htmx-internal-data']) return false;
  c.value = 'minimal';
  c.dispatchEvent(new Event('change', {bubbles: true}));
  return c.value === 'minimal';
})()`))
	r.waitFor(t, "the section bound to minimal, still open", `(() => { const s = document.querySelector('`+sec+`'); return !!s && s.dataset.preset === 'minimal' && s.dataset.locked === 'false'; })()`)

	r.send(t, "Answer on the chosen preset.")
	r.waitFor(t, "the first turn's answer", shows(answer)+` && `+idle)
	r.waitFor(t, "the section locked to the minimal chip", `(() => { const s = document.querySelector('`+sec+`'); return !!s && s.dataset.locked === 'true' && s.dataset.preset === 'minimal' && !!document.querySelector('`+sec+`-chip') && !s.querySelector('form, select'); })()`)
	tools := laneFirstTools(t, r.in.requests)
	// minimal's children: the persistent shell (pwsh on Windows, bash
	// elsewhere) and fs.tools limited to read_image, which a route whose model
	// takes no image (the lane's replay route) is not offered; the web profile
	// adds tool.todo to every preset. standard's file tools are absent.
	shell := "bash"
	if runtime.GOOS == "windows" {
		shell = "pwsh"
	}
	if want := []string{shell, "todo_write"}; !slices.Equal(tools, want) {
		t.Errorf("the first request's tool schemas %q, want minimal's %q", tools, want)
	}

	type refusal struct {
		Status int    `json:"status"`
		Reason string `json:"reason"`
	}
	// The direct post comes from a second profile, whose console is no tripwire.
	p := r.peer(t, "B")
	p.open(t)
	p.waitFor(t, "the second profile's section, read-only", `(() => { const s = document.querySelector('`+sec+`'); return !!s && s.dataset.locked === 'true' && !s.querySelector('form, select'); })()`)
	got, err := scenario.Eval[refusal](p.b, `(async () => {
  const h = JSON.parse(document.body.getAttribute('hx-headers') || '{}');
  const res = await fetch('/sessions/`+laneSession+`/preset', {method: 'PUT', credentials: 'same-origin',
    headers: Object.assign({'Accept': 'application/json'}, h), body: new URLSearchParams({_token: h['X-DSH-Token'] || '', preset: 'standard'})});
  let reason = '';
  try { reason = (await res.json()).reason || ''; } catch (_) {}
  return {status: res.status, reason};
})()`)
	if err != nil || got.Status != 409 || got.Reason != "agentpreset/locked" {
		t.Errorf("a direct put of standard after the first turn: %+v (%v), want 409 agentpreset/locked", got, err)
	}
	r.open(t)
	r.waitFor(t, "the reopened section still locked to minimal", `(() => { const s = document.querySelector('`+sec+`'); return !!s && s.dataset.locked === 'true' && s.dataset.preset === 'minimal'; })()`)

	sel := laneSelected(t, r.home)
	var picks int
	for _, s := range sel {
		if s.Cause == "select" {
			picks++
			if s.Preset != "minimal" {
				t.Errorf("agent-preset/selected cause select for %q, want minimal", s.Preset)
			}
		}
	}
	if picks != 1 || len(sel) == 0 || sel[len(sel)-1].Preset != "minimal" {
		t.Errorf("the session's agent-preset/selected records %+v: want one with cause select, the last for minimal", sel)
	}
	if w := r.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}
