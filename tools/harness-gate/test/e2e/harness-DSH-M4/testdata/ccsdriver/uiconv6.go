package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/chromedp/chromedp"
)

// uiconv6Report is the scenario's uiconv6Report (ui_conv_plan_scenario_test.go),
// what the rest phase of DH-E-UICONV-6 writes.
type uiconv6Report struct {
	DraftKept     bool     `json:"draftKept"`
	Answer        string   `json:"answer"`
	SecondRefused string   `json:"secondRefused"`
	GoalAtOnce    []bool   `json:"goalAtOnce"`
	StaleRefused  string   `json:"staleRefused"`
	Violations    []string `json:"violations"`
}

const (
	// uiconv6Ask has the model ask one question with a ten-second deadline.
	uiconv6Ask = `Call ask_user_question once now with question "Which name should the doc comment example use?", wait true and timeout_seconds 10. Ask nothing else; when it returns, end your turn.`
	// uiconv6Half and uiconv6Answer are the half answer typed before the
	// reload and the answer sent after the deadline.
	uiconv6Half   = "Grace"
	uiconv6Answer = "Grace Hopper"
	// openQuestions are the open question cards that are not plan reviews.
	openQuestions = `[...document.querySelectorAll('section.ia-question[data-state="open"]')].filter((s) => !s.querySelector('form.review-approve')).map((s) => s.dataset.iid)`
	goalDock      = `document.querySelector('#docks-goal')`
	// goalState is the goal dock's phase and revision.
	goalState = `(() => { const g = ` + goalDock + `; return g ? (g.dataset.phase || 'none') + '@' + (g.dataset.revision || '') : 'missing'; })()`
)

// uiconv6Rest is the rest phase: (3) the timed question and (4) the goal
// changes watched from a second tab, then a stale form.
func (d *driver) uiconv6Rest(r *uiconv6Report, session, keep string) error {
	if err := d.loadCookie(keep); err != nil {
		return err
	}
	url := d.origin + "/sessions/" + session
	if err := d.b.Navigate(url); err != nil {
		return err
	}
	if err := d.until(time.Minute, "the session page", ready); err != nil {
		return err
	}
	if err := d.uiconv6Question(r); err != nil {
		return err
	}
	return d.uiconv6Goal(r, url)
}

func (d *driver) uiconv6Question(r *uiconv6Report) error {
	if err := d.send(uiconv6Ask); err != nil {
		return err
	}
	var id string
	if err := d.awaitTurn(10*time.Minute, "the timed question", uiconv6Ask, func() bool {
		var ids []string
		_ = d.eval(openQuestions, &ids)
		if len(ids) > 0 {
			id = ids[0]
		}
		return id != ""
	}); err != nil {
		return err
	}
	asked := time.Now()
	d.log("question %s open", id)
	card := `section.ia-question[data-iid="` + id + `"]`
	input := card + ` input[name=text]`
	if err := d.click(input); err != nil {
		return err
	}
	if err := d.insert(uiconv6Half); err != nil {
		return err
	}
	time.Sleep(time.Second)
	// The browser's own reload (chromedp's, so its node tracking follows the new
	// document).
	if _, err := chromedp.Run(d.b.CCSContext(), chromedp.Reload()); err != nil {
		return err
	}
	if err := d.until(time.Minute, "the reloaded page", ready+` && !!document.querySelector('`+input+`')`); err != nil {
		return err
	}
	var kept string
	_ = d.eval(`document.querySelector('`+input+`').value`, &kept)
	r.DraftKept = kept == uiconv6Half
	d.log("after the reload the answer holds %q", kept)
	// Finish after the deadline: the card retargets to the late-answer form
	// (data-state pending, question.reply with its requestId).
	if wait := 12*time.Second - time.Since(asked); wait > 0 {
		time.Sleep(wait)
	}
	if err := d.until(time.Minute, "the card past its deadline", `document.querySelector('`+card+`')?.dataset.state === 'pending' && !!document.querySelector('`+card+` form input[name=requestId]')`); err != nil {
		return err
	}
	if err := d.click(input); err != nil {
		return err
	}
	_ = d.eval(`(document.querySelector('`+input+`').select(), true)`, new(bool))
	if err := d.insert(uiconv6Answer); err != nil {
		return err
	}
	// The form as the page held it, for the second answer.
	var form struct{ Action, Token, RequestID string }
	if err := d.eval(`(() => { const f = document.querySelector('`+card+` form'); return { action: f.action, token: f.elements['_token'].value, requestID: f.elements['requestId'].value }; })()`, &form); err != nil {
		return err
	}
	if err := d.click(card + ` button[data-default]`); err != nil {
		return err
	}
	if err := d.until(time.Minute, "the late answer taken", `document.querySelector('`+card+`')?.dataset.state === 'answered'`); err != nil {
		return err
	}
	r.Answer = uiconv6Answer
	d.log("question %s answered late", id)
	// A second answer from the same form is refused. It is a new request, so it
	// carries its own requestId: the form's own id would make it a retry of the
	// first answer, which the host completes rather than refuses.
	tok, _ := json.Marshal(form.Token)
	act, _ := json.Marshal(form.Action)
	rid, _ := json.Marshal(form.RequestID + "-second")
	var second struct {
		Status int
		Body   string
	}
	if err := d.eval(fmt.Sprintf(`(async (action, token, rid) => { const r = await fetch(action, { method: 'POST', headers: { 'HX-Request': 'true', 'X-DSH-Token': `+tokenJS+`, 'Content-Type': 'application/x-www-form-urlencoded' },
  body: '_token=' + encodeURIComponent(token) + '&requestId=' + encodeURIComponent(rid) + '&text=' + encodeURIComponent('a second answer') });
  return { status: r.status, body: (await r.text()).slice(0, 300) }; })(%s, %s, %s)`, act, tok, rid), &second); err != nil {
		return err
	}
	d.log("second answer: %d %s", second.Status, second.Body)
	if second.Status == 409 {
		r.SecondRefused = fmt.Sprintf("%d %s", second.Status, second.Body)
	}
	return nil
}

// uiconv6Goal creates, pauses, raises, resumes and clears a goal from the
// page's goal dock while a second tab on the same session watches, and
// submits a form from that tab with the revision it held before the resume.
func (d *driver) uiconv6Goal(r *uiconv6Report, url string) error {
	tab, cancel := chromedp.NewContext(d.b.CCSContext())
	defer cancel()
	if _, err := chromedp.Run(tab, chromedp.Navigate(url)); err != nil {
		return err
	}
	other := func(expr string, v any) error {
		raw, err := chromedp.Run(tab, chromedp.Evaluate[json.RawMessage](expr))
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, v)
	}
	end := time.Now().Add(time.Minute)
	for {
		var ok bool
		if other(`!!document.querySelector('#docks-goal') && document.querySelector('#ui-state')?.dataset.state === 'live'`, &ok) == nil && ok {
			break
		}
		if time.Now().After(end) {
			return errors.New("the second tab drew no goal dock")
		}
		time.Sleep(200 * time.Millisecond)
	}
	var stale string
	steps := []struct {
		name, phase string
		do          func() error
	}{
		{"create", "active", func() error { return d.goalEdit("Keep the doc comment example current", "3") }},
		{"pause", "paused", func() error { return d.click("#docks-goal-pause") }},
		{"limit", "paused", func() error { return d.goalEdit("", "6") }},
		{"resume", "active", func() error {
			// The second tab's form as it stands before the resume: stale after it.
			if err := other(`document.querySelector('#docks-goal input[name=revision]').value`, &stale); err != nil {
				return err
			}
			return d.click("#docks-goal-resume")
		}},
		{"clear", "none", func() error { return d.click("#docks-goal-clear") }},
	}
	for _, s := range steps {
		var before string
		_ = d.eval(goalState, &before)
		if err := s.do(); err != nil {
			return fmt.Errorf("goal %s: %w", s.name, err)
		}
		var now string
		if err := d.until(30*time.Second, "goal "+s.name, goalState+` !== `+jsString(before)+` && `+goalState+`.startsWith('`+s.phase+`@')`); err != nil {
			return err
		}
		_ = d.eval(goalState, &now)
		// At once: the second tab draws the same state within two seconds.
		seen, at := "", time.Now()
		for time.Since(at) < 2*time.Second && seen != now {
			_ = other(goalState, &seen)
			time.Sleep(100 * time.Millisecond)
		}
		r.GoalAtOnce = append(r.GoalAtOnce, seen == now)
		d.log("goal %s: %s, second tab %s after %s", s.name, now, seen, time.Since(at).Round(time.Millisecond))
		if s.name == "resume" {
			if err := d.staleForm(r, other, stale); err != nil {
				return err
			}
		}
	}
	return nil
}

// click clicks sel once it is visible, or fails after 30 seconds (chromedp's
// Click waits for ever).
func (d *driver) click(sel string) error {
	ctx, cancel := context.WithTimeout(d.b.CCSContext(), 30*time.Second)
	defer cancel()
	if _, err := chromedp.Run(ctx, chromedp.Click(chromedp.CSS(sel))); err != nil {
		return fmt.Errorf("clicking %s: %w", sel, err)
	}
	return nil
}

// goalEdit saves the goal dock's edit form with objective (unchanged when "")
// and maxRounds typed in.
func (d *driver) goalEdit(objective, maxRounds string) error {
	for _, f := range []struct{ name, value string }{{"objective", objective}, {"maxRounds", maxRounds}} {
		if f.value == "" {
			continue
		}
		sel := `#docks-goal form.goal-edit input[name=` + f.name + `]`
		if err := d.click(sel); err != nil {
			return err
		}
		_ = d.eval(`(document.querySelector('`+sel+`').select(), true)`, new(bool))
		if err := d.insert(f.value); err != nil {
			return err
		}
	}
	return d.click("#docks-goal-save")
}

// staleForm submits the second tab's edit form with the revision it held
// before the resume and records the refusal the dock shows.
func (d *driver) staleForm(r *uiconv6Report, other func(string, any) error, stale string) error {
	var before string
	_ = other(goalState, &before)
	var ok bool
	if err := other(`(() => { const f = document.querySelector('#docks-goal form.goal-edit'); f.elements['revision'].value = `+jsString(stale)+`;
  f.elements['maxRounds'].value = '9'; f.querySelector('#docks-goal-save').click(); return true; })()`, &ok); err != nil {
		return err
	}
	end := time.Now().Add(30 * time.Second)
	for time.Now().Before(end) {
		var notice string
		_ = other(`(document.querySelector('#docks-goal .docks-status')?.textContent || '').trim()`, &notice)
		if notice != "" {
			var now string
			_ = other(goalState, &now)
			r.StaleRefused = notice + " (" + now + ")"
			d.log("stale form at revision %s: %q, the dock shows %s (was %s)", stale, notice, now, before)
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	d.log("stale form at revision %s: no refusal shown", stale)
	return nil
}
