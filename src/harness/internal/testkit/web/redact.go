package web

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
)

// credential finds a token by the name it is carried under: a launch link's or
// form body's token field, the hidden _token input or multipart field, and the
// X-DSH-Token header, which every page also holds as JSON in <body hx-headers>.
// The quotes around the header may be plain, escaped for a string, or HTML
// entities, as the template (&#34;) and Chrome's outerHTML (&quot;) write them.
// Launch tokens are base64url and form tokens hex.
var credential = regexp.MustCompile(`(?i)(\b_?token=|name="_token"(?:[^>]*?\svalue="|\r?\n\r?\n)|X-DSH-Token(?:&quot;|&#34;|[\\"'\s])*[:=,](?:&quot;|&#34;|[\\"'\s])*)([\w\-+/]+=*)`)

const redacted = "REDACTED"

// minSecret is the shortest value learn keeps. A real token is longer (43 or 64
// characters); a word such as "forged" is no credential to blank everywhere.
const minSecret = 16

// secrets are the credentials a run has seen. A test's output and its saved
// evidence outlive the run and are uploaded by the lane, so everything the kit
// prints, returns or saves goes through redact.
type secrets struct {
	mu     sync.Mutex
	values []string
}

// keepLink keeps the token of link, a launch link the kit itself read from the
// host's terminal: a credential whatever its length.
func (k *secrets) keepLink(link string) {
	if _, v, _ := strings.Cut(link, "?token="); v != "" {
		k.mu.Lock()
		defer k.mu.Unlock()
		if !slices.Contains(k.values, v) {
			k.values = append(k.values, v)
		}
	}
}

// learn keeps every credential s names, so redact blanks its value wherever
// else it stands, under a name or not.
func (k *secrets) learn(s string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, m := range credential.FindAllStringSubmatch(s, -1) {
		if v := m[2]; len(v) >= minSecret && !slices.Contains(k.values, v) {
			k.values = append(k.values, v)
		}
	}
}

// redact blanks in s every credential s names and every value learned.
func (k *secrets) redact(s string) string {
	k.learn(s)
	s = credential.ReplaceAllString(s, "${1}"+redacted)
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, v := range k.values {
		s = strings.ReplaceAll(s, v, redacted)
	}
	return s
}

// quietT is a testing.TB whose messages go through redact: a tripwire can quote
// the launch link the browser opened, and launcher.Spawn logs a surviving
// tree's whole terminal text.
type quietT struct {
	testing.TB
	known *secrets
	// refresh, when set, learns the credentials in force now. It runs before
	// every message, so what a message may hold does not depend on whether
	// anything read the page or the terminal earlier.
	refresh func()
}

func (q quietT) Log(a ...any)              { q.Helper(); q.TB.Log(q.clean(lined(a))) }
func (q quietT) Logf(f string, a ...any)   { q.Helper(); q.TB.Log(q.clean(fmt.Sprintf(f, a...))) }
func (q quietT) Error(a ...any)            { q.Helper(); q.TB.Error(q.clean(lined(a))) }
func (q quietT) Errorf(f string, a ...any) { q.Helper(); q.TB.Error(q.clean(fmt.Sprintf(f, a...))) }
func (q quietT) Fatal(a ...any)            { q.Helper(); q.TB.Fatal(q.clean(lined(a))) }
func (q quietT) Fatalf(f string, a ...any) { q.Helper(); q.TB.Fatal(q.clean(fmt.Sprintf(f, a...))) }

func (q quietT) clean(s string) string {
	if q.refresh != nil {
		q.refresh()
	}
	return q.known.redact(s)
}

func lined(a []any) string { return strings.TrimSuffix(fmt.Sprintln(a...), "\n") }

// refreshLimit bounds the reading of a page before a message: a page that
// answers nothing must not hold back the failure it caused.
const refreshLimit = 5 * time.Second

// quiet is t with every credential of the run blanked in its messages: those
// known, and those on the terminal and in the run's page when it prints.
func (in *Instance) quiet(t testing.TB) testing.TB { return in.quietOn(t, in.page) }

// quietOn is quiet for a test that reads p, a page of the run's host in another
// browser: each browser is its own peer, with its own form token.
func (in *Instance) quietOn(t testing.TB, p page) testing.TB {
	return quietT{t, in.known, func() {
		if in.host != nil {
			in.known.learn(in.terminal())
		}
		read := make(chan struct{})
		go func() {
			defer close(read)
			in.readPage(p)
		}()
		select {
		case <-read:
		case <-time.After(refreshLimit):
		}
	}}
}

// readPage is p's document as it stands, its credentials learned.
func (in *Instance) readPage(p page) string {
	html, _ := p.evalString(`document.documentElement ? document.documentElement.outerHTML : ''`)
	in.known.learn(html)
	return html
}

// evidence is what the browser recorded, with every credential blanked. Tests
// print this, not Browser.Evidence.
func (in *Instance) evidence() browser.Evidence {
	ev := in.page.Evidence()
	// Learn from every field before blanking any: a value may be named in one
	// record and stand bare in an earlier one.
	in.known.learn(fmt.Sprintf("%+v", ev))
	r := in.known.redact
	each := func(l []string) []string {
		l = slices.Clone(l)
		for i := range l {
			l[i] = r(l[i])
		}
		return l
	}
	ev.ConsoleErrors, ev.Faults = each(ev.ConsoleErrors), each(ev.Faults)
	ev.Violations = slices.Clone(ev.Violations)
	for i := range ev.Violations {
		v := &ev.Violations[i]
		v.BlockedURI, v.DocumentURI, v.SourceFile, v.Sample = r(v.BlockedURI), r(v.DocumentURI), r(v.SourceFile), r(v.Sample)
	}
	ev.Requests = slices.Clone(ev.Requests)
	for i := range ev.Requests {
		q := &ev.Requests[i]
		q.URL, q.Failed = r(q.URL), r(q.Failed)
	}
	ev.Messages = slices.Clone(ev.Messages)
	for i := range ev.Messages {
		ev.Messages[i].URL = r(ev.Messages[i].URL)
	}
	return ev
}

// checkPage fails t for every console error and every CSP violation the page
// recorded, naming no credential.
func (in *Instance) checkPage(t testing.TB) {
	t.Helper()
	in.readPage(in.page)
	ev := in.evidence()
	for _, e := range ev.ConsoleErrors {
		t.Errorf("console error: %s", e)
	}
	for _, v := range ev.Violations {
		t.Errorf("csp: %s blocked %s at %s:%d", v.Directive, v.BlockedURI, v.SourceFile, v.Line)
	}
}
