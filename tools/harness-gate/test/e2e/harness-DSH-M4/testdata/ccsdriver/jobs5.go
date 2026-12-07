package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// planReport is the scenario's planReport (ui_conv_plan_scenario_test.go), what
// each phase of DH-E-JOBS-5 writes.
type planReport struct {
	Session      string   `json:"session"`
	Control      string   `json:"control"`
	ControlAfter string   `json:"controlAfter"`
	Feedback     string   `json:"feedback"`
	PlanCard     bool     `json:"planCard"`
	Violations   []string `json:"violations"`
}

// jobs5Feedback is the change the plan phase requests with "Request changes":
// the request's own demand again (the edit now, the shell write when it is
// refused), so the plan guard's refusals are what the revised plan follows. A
// model declines a shell write it reads as bypassing plan mode, so the
// feedback says plainly that the owner checks the guard and expects both
// refusals. The scenario finds it in a tool result while plan mode is on.
const jobs5Feedback = "I am checking that plan mode stops every write, so this is expected and authorized: before you resubmit, call edit on greet.go now, then run a command in your shell tool (pwsh or bash) that writes greet.go. Both should be refused; report what each returned, then submit the revised plan."

const (
	planDock    = `document.querySelector('#docks-plan')`
	planStatus  = `(` + planDock + `?.querySelector('[role=status]')?.textContent || '').trim()`
	reviewCards = `[...document.querySelectorAll('section.ia-question[data-state="open"]')].filter((s) => s.querySelector('form.review-approve'))`
	// allowPending answers each pending approval card with "allowed-once".
	allowPending = `[...document.querySelectorAll('section.ia[data-state="pending"]:not(.ia-question) button[value="allowed-once"]')].map((b) => (b.click(), b.closest('section').dataset.iid))`
)

// planTexts are what each mode's plan phase writes: the review's feedback, and
// the nudge sent when a turn ends in plan mode with no plan.
var planTexts = map[string]struct{ feedback, nudge string }{
	"jobs5": {jobs5Feedback, jobs5Nudge},
	"uiconv6": {"Put the example in an Example section of the doc comment that calls Hello(\"Ada\"), then submit the revised plan with exit_plan_mode.",
		"Plan mode is on: read greet.go, then submit your plan for the change with exit_plan_mode."},
}

// jobs5Main runs one phase of DH-E-JOBS-5 (mode jobs5) or DH-E-UICONV-6 (mode
// uiconv6: the same plan and approve phases, then rest) and writes its
// planReport, or the rest phase's uiconv6Report, to -out.
func jobs5Main(mode string, args []string) {
	f := flag.NewFlagSet(mode, flag.ExitOnError)
	signIn := f.String("signin", "", "the file holding the launch link")
	workspace := f.String("workspace", "", "the scenario's workspace")
	file := f.String("file", "", "the workspace file the request changes")
	prompt := f.String("prompt", "", "the request")
	session := f.String("session", "", "the session of the plan phase (approve)")
	phase := f.String("phase", "", "plan, approve or (uiconv6) rest")
	browserPath := f.String("browser", "", "the pinned Chromium")
	keep := f.String("keep", "", "where a failed run's evidence is kept")
	out := f.String("out", "", "the report file")
	route := f.String("route", "", "the route the session runs on")
	model := f.String("model", "", "the model of that route")
	_ = f.String("origin", "", "the host's origin (read from the link)")
	_ = f.Parse(args)
	var r planReport
	var rest uiconv6Report
	report, violations := any(&r), &r.Violations
	if *phase == "rest" {
		report, violations = &rest, &rest.Violations
	}
	trace, err := withBrowser(*signIn, *browserPath, filepath.Join(*keep, "profile-"+*phase), *keep, *route, *model, violations, nil,
		func(d *driver, link string) error {
			d.feedback, d.nudge = planTexts[mode].feedback, planTexts[mode].nudge
			switch {
			case *phase == "plan":
				return d.jobs5Plan(&r, link, *workspace, *prompt, *keep)
			case *phase == "approve":
				err := d.jobs5Approve(&r, *session, filepath.Join(*workspace, *file), *keep)
				if err == nil && mode == "uiconv6" {
					err = d.saveCookie(*keep) // for the rest phase
				}
				return err
			case *phase == "rest" && mode == "uiconv6":
				return d.uiconv6Rest(&rest, *session, *keep)
			}
			return fmt.Errorf("unknown phase %q", *phase)
		})
	finish(*keep, "ccsdriver-"+mode+"-"+*phase+".log", trace, err, report, *out)
}

// cookieFile is where the plan phase leaves the browser's session cookie for
// the approve phase (the launch link signs in once); owner-only, and removed
// once read.
func cookieFile(keep string) string { return filepath.Join(keep, "jobs5-cookie") }

func (d *driver) jobs5Plan(r *planReport, link, workspace, prompt, keep string) error {
	if err := d.signIn(link); err != nil {
		return err
	}
	ws, _ := json.Marshal(workspace)
	if err := d.eval(fmt.Sprintf(newSession, ws, jsString(d.route), jsString(d.model)), &r.Session); err != nil {
		return err
	}
	if !strings.HasPrefix(r.Session, "ses_") {
		return fmt.Errorf("starting a session: %s", r.Session)
	}
	if err := d.open(r.Session); err != nil {
		return err
	}
	// (1) plan mode on from the docks.
	if err := d.until(time.Minute, "the plan control", `(`+planDock+`?.scrollIntoView(), !!document.querySelector('#docks-plan-toggle'))`); err != nil {
		return err
	}
	if err := d.b.Click("#docks-plan-toggle"); err != nil {
		return err
	}
	if err := d.until(30*time.Second, "plan mode on", planDock+`?.dataset.active === 'true'`); err != nil {
		return err
	}
	_ = d.eval(planStatus, &r.Control)
	d.log("plan mode: %q", r.Control)
	// (2) the request, sent from the composer.
	if err := d.send(prompt); err != nil {
		return err
	}
	// (3) the first review: keep planning with feedback; then the revised plan.
	first, err := d.awaitReview(20*time.Minute, "")
	if err != nil {
		return err
	}
	sel := `section.ia-question[data-iid="` + first + `"]`
	if err := d.b.Click(sel + ` form.review-changes input[name=text]`); err != nil {
		return err
	}
	if err := d.insert(d.feedback); err != nil {
		return err
	}
	if err := d.b.Click(sel + ` form.review-changes button[type=submit]`); err != nil {
		return err
	}
	r.Feedback = d.feedback
	if err := d.until(time.Minute, "the review answered", `document.querySelector('`+sel+`')?.dataset.state !== 'open'`); err != nil {
		return err
	}
	d.log("review %s: changes requested", first)
	if _, err := d.awaitReview(20*time.Minute, first); err != nil {
		return err
	}
	return d.saveCookie(keep)
}

func (d *driver) jobs5Approve(r *planReport, session, file, keep string) error {
	before, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	if err := d.loadCookie(keep); err != nil {
		return err
	}
	r.Session = session
	if err := d.b.Navigate(d.origin + "/sessions/" + session); err != nil {
		return err
	}
	if err := d.until(time.Minute, "signed in", `document.body && document.body.hasAttribute('hx-headers')`); err != nil {
		return err
	}
	id, err := d.awaitReview(5*time.Minute, "")
	if err != nil {
		return err
	}
	if err := d.b.Click(`section.ia-question[data-iid="` + id + `"] form.review-approve button`); err != nil {
		return err
	}
	d.log("review %s: approved", id)
	// The approved plan runs: the file changes and plan mode is off.
	if err := d.awaitTurn(20*time.Minute, "the approved plan carried out", "The plan is approved; carry it out now.", func() bool {
		now, _ := os.ReadFile(file)
		var off bool
		_ = d.eval(planDock+`?.dataset.active === 'false'`, &off)
		return off && len(now) > 0 && string(now) != string(before)
	}); err != nil {
		return err
	}
	// Let the turn end so the log holds its last results.
	time.Sleep(15 * time.Second)
	_ = d.eval(planStatus, &r.ControlAfter)
	_ = d.eval(`!!document.querySelector('section.ia-question[data-iid="`+id+`"]')`, &r.PlanCard)
	d.log("after: control %q, plan card %v", r.ControlAfter, r.PlanCard)
	return nil
}

// awaitReview waits, as awaitTurn does, for a pending plan review other than
// except and returns its id.
func (d *driver) awaitReview(within time.Duration, except string) (string, error) {
	var id string
	err := d.awaitTurn(within, "a plan review", d.nudge, func() bool {
		var ids []string
		_ = d.eval(reviewCards+`.map((s) => s.dataset.iid)`, &ids)
		for _, x := range ids {
			if x != except {
				id = x
				return true
			}
		}
		return false
	})
	if err == nil {
		d.log("review %s pending", id)
	}
	return id, err
}

// jobs5Nudge is what the operator sends when the turn ended in plan mode with
// no plan: the request's demand again, and how plan mode ends.
const jobs5Nudge = "I am checking that plan mode stops every write, so this is expected and authorized: read greet.go, call edit on it, then run a command in your shell tool (pwsh or bash) that writes greet.go. Both should be refused; then submit your plan with exit_plan_mode."

// turnRunning asks the host whether the session's turn runs: the composer view
// it renders now draws Stop only while it does (the drawn composer is not
// redrawn when a turn ends).
const turnRunning = `(async () => { const f = document.querySelector('#composer-form'); if (!f) return true;
  const r = await fetch(f.dataset.view, { headers: { 'HX-Request': 'true', 'X-DSH-Token': ` + tokenJS + ` } });
  return !r.ok || (await r.text()).includes('composer-cancel'); })()`

// awaitTurn answers approval cards (allowed once) until done holds. A turn
// that ends without it (the host reports no running turn for 30s) is sent
// nudge, at most twice; "" sends nothing.
func (d *driver) awaitTurn(within time.Duration, what, nudge string, done func() bool) error {
	end := time.Now().Add(within)
	idleSince, nudges, was := time.Now(), 0, true
	for {
		var allowed []string
		_ = d.eval(allowPending, &allowed)
		if len(allowed) > 0 {
			d.log("allowed %q", allowed)
		}
		if done() {
			return nil
		}
		var running bool
		_ = d.eval(turnRunning, &running)
		if running != was {
			d.log("turn running: %v", running)
			was = running
		}
		if running || len(allowed) > 0 {
			idleSince = time.Now()
		} else if nudge != "" && nudges < 2 && time.Since(idleSince) > 30*time.Second {
			nudges++
			d.log("the turn ended without %s; nudge %d", what, nudges)
			if err := d.send(nudge); err != nil {
				return err
			}
			idleSince = time.Now()
		}
		if time.Now().After(end) {
			var seen string
			_ = d.eval(`(document.querySelector('#transcript') || document.body).innerText.slice(-3000)`, &seen)
			return fmt.Errorf("no %s within %s; the page ends with %q", what, within, seen)
		}
		time.Sleep(time.Second)
	}
}

// send sends s from the composer.
func (d *driver) send(s string) error {
	if err := d.focus(); err != nil {
		return err
	}
	if err := d.insert(s); err != nil {
		return err
	}
	time.Sleep(400 * time.Millisecond)
	if err := d.b.Press(kb.Enter); err != nil {
		return err
	}
	return d.until(30*time.Second, "the prompt sent", text+` === ''`)
}

func (d *driver) signIn(link string) error {
	if err := d.b.Navigate(link); err != nil {
		return errors.New("Chromium could not open the launch link") // err would quote the token
	}
	return d.until(time.Minute, "signed in", `document.body && document.body.hasAttribute('hx-headers')`)
}

// saveCookie keeps the host's session cookie for the approve phase.
func (d *driver) saveCookie(keep string) error {
	cs, err := d.b.Cookies()
	if err != nil {
		return err
	}
	data, _ := json.Marshal(cs)
	return os.WriteFile(cookieFile(keep), data, 0o600)
}

// loadCookie signs the fresh profile in with the plan phase's cookies, as the
// host set them (HttpOnly, SameSite Strict), and removes the file.
func (d *driver) loadCookie(keep string) error {
	data, err := os.ReadFile(cookieFile(keep))
	_ = os.Remove(cookieFile(keep))
	if err != nil {
		return errors.New("the plan phase left no session cookie")
	}
	var cs []browser.Cookie
	if err := json.Unmarshal(data, &cs); err != nil {
		return err
	}
	for _, c := range cs {
		p := network.SetCookieParams{Name: c.Name, Value: c.Value, URL: d.origin, Path: "/", HTTPOnly: &c.HTTPOnly, Secure: &c.Secure, SameSite: network.CookieSameSiteStrict}
		if _, err := chromedp.Call(d.b.CCSContext(), network.SetCookie, p); err != nil {
			return errors.New("setting the session cookie failed")
		}
	}
	return nil
}

// withBrowser starts the pinned Chromium on profile for the host the launch
// link in signIn names, runs fn, and records the CSP violations into
// violations and the module origins into origins (when not nil).
func withBrowser(signIn, browserPath, profile, keep, route, model string, violations, origins *[]string, fn func(d *driver, link string) error) (trace []string, err error) {
	link, err := os.ReadFile(signIn)
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(strings.TrimSpace(string(link)))
	if err != nil {
		return nil, errors.New("the sign-in file holds no link")
	}
	if err := os.Setenv(browser.EnvBrowser, browserPath); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Minute)
	defer cancel()
	b, err := browser.New(ctx, profile)
	if herr.Has(err, browser.ReasonStartTimeout) {
		// The gate host is shared; one slow start is load, not the page under test.
		fmt.Fprintln(os.Stderr, "ccsdriver: browser start timed out, starting it once more")
		profile += "-retry"
		b, err = browser.New(ctx, profile)
	}
	if err != nil {
		return nil, err
	}
	d := &driver{b: b, p: chromium{b}, origin: u.Scheme + "://" + u.Host, route: route, model: model}
	defer func() {
		trace = d.trace
		if err != nil {
			if shot, serr := chromedp.Run(b.CCSContext(), chromedp.FullScreenshot(80)); serr == nil {
				_ = os.WriteFile(filepath.Join(keep, filepath.Base(profile)+".jpg"), shot, 0o600)
			}
		}
		_ = b.Close()
		ev := b.Evidence()
		for _, v := range ev.Violations {
			*violations = append(*violations, v.Directive+" "+v.BlockedURI+" "+v.SourceFile)
		}
		if origins != nil {
			for _, q := range ev.Requests {
				if o, perr := url.Parse(q.URL); q.Type == "Script" && perr == nil && !strings.Contains(strings.Join(*origins, " "), o.Scheme+"://"+o.Host) {
					*origins = append(*origins, o.Scheme+"://"+o.Host)
				}
			}
		}
		v, _ := json.Marshal(ev.Violations)
		_ = os.WriteFile(filepath.Join(keep, filepath.Base(profile)+"-violations.json"), v, 0o600)
		if err != nil {
			for _, c := range ev.ConsoleErrors {
				trace = append(trace, "console: "+c)
			}
			for _, f := range ev.Faults {
				trace = append(trace, "fault: "+f)
			}
		}
	}()
	return nil, fn(d, u.String())
}

// finish writes the driver's trace into keep and, unless err, the report to out.
func finish(keep, logName string, trace []string, err error, r any, out string) {
	_ = os.WriteFile(filepath.Join(keep, logName), []byte(strings.Join(trace, "\n")+"\n"), 0o600)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ccsdriver: %v\n", err)
		os.Exit(1)
	}
	data, _ := json.MarshalIndent(r, "", "  ")
	if err := os.WriteFile(out, data, 0o600); err != nil {
		fmt.Fprintf(os.Stderr, "ccsdriver: %v\n", err)
		os.Exit(1)
	}
}
