package keys_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/keys"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

type problem struct {
	Status int    `json:"status"`
	Code   string `json:"code"`
	Detail string `json:"detail"`
	Reason string `json:"reason"`
}

// submit posts the rebinding form as who, same-origin, with who's form token
// unless token says otherwise, and answers the status and the decoded Problem.
func (m mounted) submit(t *testing.T, who, lang string, fields url.Values, token ...string) (int, problem) {
	t.Helper()
	tok := peers[who].FormToken()
	if len(token) > 0 {
		tok = token[0]
	}
	if tok != "" {
		fields.Set(web.TokenField, tok)
	}
	req := httptest.NewRequest(http.MethodPost, "http://dsh.test"+keys.RoutePattern, strings.NewReader(fields.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://dsh.test")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Accept-Language", lang)
	req.Header.Set("X-Peer", who)
	rec := httptest.NewRecorder()
	m.routes.ServeHTTP(rec, req)
	var p problem
	if rec.Code != http.StatusNoContent {
		if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
			t.Fatalf("POST %s: %d %q is not a Problem: %v", keys.RoutePattern, rec.Code, rec.Body.String(), err)
		}
	}
	return rec.Code, p
}

// The rebinding form, submitted over HTTP through host.web's pipeline, rebinds
// the submitter's own keymap (204, the #ui-keys table follows); a conflicting
// chord is 409 with a message in the request's language naming the command
// that holds it, by label and id; a reset onto a held default is refused the
// same way; a bad chord is 422, an unknown command 404, a forged request 403,
// and none of the refusals changes the stored keymap.
//
//dsh:test DH-T-UICORE-10
func TestRebindingFormOverHTTP(t *testing.T) {
	m := mount(t)
	owner, guest := peers["owner"].p, peers["guest"].p
	// A second global command, so nav.focus's Ctrl+K is contested in its scope.
	if _, err := m.reg.Add(keys.Command{ID: "nav.send", Label: msg.KeysComposerSend, Default: "Ctrl+Enter", Scope: keys.ScopeGlobal}); err != nil {
		t.Fatal(err)
	}

	if code, p := m.submit(t, "owner", "en", url.Values{keys.FieldCommand: {"composer.send"}, keys.FieldChord: {"ctrl+k"}}); code != http.StatusNoContent {
		t.Fatalf("composer.send to Ctrl+K in its own scope: %d %+v, want 204", code, p)
	}
	if got := chordOf(t, m.reg, owner, "composer.send"); got != "Ctrl+K" {
		t.Errorf("owner's composer.send = %s, want Ctrl+K", got)
	}
	if got := chordOf(t, m.reg, guest, "composer.send"); got != "Ctrl+Enter" {
		t.Errorf("guest's composer.send = %s, want the default: the owner rebound only their own", got)
	}

	for lang, label := range map[string]string{"en": "Go to the navigation", "zh": "转到导航"} {
		code, p := m.submit(t, "owner", lang, url.Values{keys.FieldCommand: {"nav.send"}, keys.FieldChord: {"Ctrl+K"}})
		if code != http.StatusConflict || p.Reason != string(keys.ReasonConflict) ||
			!strings.Contains(p.Detail, label) || !strings.Contains(p.Detail, "nav.focus") || !strings.Contains(p.Detail, "Ctrl+K") {
			t.Errorf("%s: nav.send to Ctrl+K: %d %+v, want 409 naming %q (nav.focus)", lang, code, p, label)
		}
	}
	if got := chordOf(t, m.reg, owner, "nav.send"); got != "Ctrl+Enter" {
		t.Errorf("nav.send = %s after the refusal, want Ctrl+Enter", got)
	}

	// nav.focus moves off Ctrl+K, nav.send takes it; resetting nav.focus is then
	// refused naming nav.send, and the empty chord changes nothing.
	for _, f := range []url.Values{{keys.FieldCommand: {"nav.focus"}, keys.FieldChord: {"Ctrl+J"}}, {keys.FieldCommand: {"nav.send"}, keys.FieldChord: {"Ctrl+K"}}} {
		if code, p := m.submit(t, "owner", "en", f); code != http.StatusNoContent {
			t.Fatalf("%v: %d %+v, want 204", f, code, p)
		}
	}
	if code, p := m.submit(t, "owner", "en", url.Values{keys.FieldCommand: {"nav.focus"}, keys.FieldChord: {""}}); code != http.StatusConflict ||
		!strings.Contains(p.Detail, "nav.send") || !strings.Contains(p.Detail, "Send the message") {
		t.Errorf("reset of nav.focus onto nav.send's Ctrl+K: %d %+v, want 409 naming nav.send", code, p)
	}
	if got := chordOf(t, m.reg, owner, "nav.focus"); got != "Ctrl+J" {
		t.Errorf("nav.focus = %s after the refused reset, want Ctrl+J", got)
	}

	for _, c := range []struct {
		name   string
		fields url.Values
		token  []string
		status int
		reason string
	}{
		{"a browser-kept chord", url.Values{keys.FieldCommand: {"nav.focus"}, keys.FieldChord: {"Ctrl+T"}}, nil, http.StatusUnprocessableEntity, string(keys.ReasonInvalid)},
		{"a malformed chord", url.Values{keys.FieldCommand: {"nav.focus"}, keys.FieldChord: {"Ctrl+Nope"}}, nil, http.StatusUnprocessableEntity, string(keys.ReasonInvalid)},
		{"an unknown command", url.Values{keys.FieldCommand: {"nav.missing"}, keys.FieldChord: {"Ctrl+M"}}, nil, http.StatusNotFound, string(keys.ReasonUnknown)},
		{"no command", url.Values{keys.FieldChord: {"Ctrl+M"}}, nil, http.StatusUnprocessableEntity, ""},
		{"no form token", url.Values{keys.FieldCommand: {"nav.focus"}, keys.FieldChord: {"Ctrl+M"}}, []string{""}, http.StatusForbidden, ""},
		{"another peer's token", url.Values{keys.FieldCommand: {"nav.focus"}, keys.FieldChord: {"Ctrl+M"}}, []string{peers["guest"].FormToken()}, http.StatusForbidden, ""},
	} {
		code, p := m.submit(t, "owner", "en", c.fields, c.token...)
		if code != c.status || p.Reason != c.reason {
			t.Errorf("%s: %d %+v, want %d reason %q", c.name, code, p, c.status, c.reason)
		}
	}
	if got := chordOf(t, m.reg, owner, "nav.focus"); got != "Ctrl+J" {
		t.Errorf("nav.focus = %s after the refusals, want Ctrl+J", got)
	}
}
