//go:build scenario

package scenarios

import (
	"context"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// setupAnswer is one answer of the first-run flow, redirects not followed.
type setupAnswer struct {
	code int
	to   string
	body string
}

// TestWebappFirstRun is TC-34 (DH-D-WEBAPP-3, C157; implementation-plan.md
// 45.1).
//
// Given dsh web, built with the testhook tag from this checkout, on a scratch
// empty home,
// When the signed-in owner opens /,
// Then it answers 303 to /setup; a save while model requests are off stores
// nothing (DH-ADR-9); once the owner switches model requests on with the Data
// sharing section's own forms, saving a provider and its key through the setup
// form opens the session view, / serves it, and after a restart on the same
// home / still serves it. No answer carries the key.
// Cleanup: the hosts stop and the scratch directories are removed.
func TestWebappFirstRun(t *testing.T) {
	const key = "sk-scenario-first-run-Q7m2"
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Minute)
	defer cancel()
	root, err := os.MkdirTemp("", "dshf-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	dshHome := filepath.Join(root, "home")
	start := func() (*dshHost, *storageClient) {
		t.Helper()
		h := startDshOnTerminal(t, []string{"DSH_HOME=" + dshHome}, dshBinary(t, "testhook"),
			"--home", dshHome, "--layer", writeLayer(t, s19NoOpen), "web")
		t.Cleanup(func() { _ = terminate(t, h); h.await(time.Minute) })
		return h, storageSignIn(t, ctx, storageLaunchLink(t, h, 2*time.Minute))
	}
	var answers []string
	raw := func(c *storageClient, method, path string, form url.Values) setupAnswer {
		t.Helper()
		var body io.Reader
		if form != nil {
			body = strings.NewReader(form.Encode())
		}
		req, err := http.NewRequestWithContext(ctx, method, c.origin+path, body)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Accept", "text/html")
		req.Header.Set("Accept-Language", "en")
		if method != http.MethodGet {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Origin", c.origin)
			req.Header.Set("X-DSH-Token", c.token)
			req.Header.Set("HX-Request", "true")
		}
		noFollow := *c.http
		noFollow.Timeout = time.Minute
		noFollow.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		resp, err := noFollow.Do(req)
		if err != nil {
			t.Fatalf("%s %s failed", method, path) // err quotes the URL
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		to := resp.Header.Get("HX-Redirect")
		if to == "" {
			to = resp.Header.Get("Location")
		}
		answers = append(answers, string(b))
		t.Logf("%s %s -> %d %s", method, path, resp.StatusCode, to)
		return setupAnswer{resp.StatusCode, to, string(b)}
	}

	h, c := start()
	if a := raw(c, http.MethodGet, "/", nil); a.code != http.StatusSeeOther || a.to != "/setup" {
		t.Fatalf("an empty home's / answered %d %q, want 303 to /setup", a.code, a.to)
	}
	if a := raw(c, http.MethodGet, "/setup", nil); a.code != http.StatusOK || !strings.Contains(a.body, `id="setup-form"`) ||
		!strings.Contains(a.body, `data-consent="off"`) || !strings.Contains(a.body, `id="setup-notice"`) {
		t.Fatalf("the setup page (%d) lacks the form, the consent state or the notice:\n%s", a.code, a.body)
	}
	stand, authorized := uisetStandIn(t, key)
	credential := url.Values{"provider": {"llm.openai-chat"}, "key": {key}, "baseURL": {stand.URL + "/v1"}, "model": {"m-1"}}
	if a := raw(c, http.MethodPost, "/setup/credential", credential); a.code != http.StatusUnprocessableEntity || !strings.Contains(a.body, "Data sharing") {
		t.Fatalf("a save with model requests off answered %d:\n%s", a.code, a.body)
	}
	if a := raw(c, http.MethodGet, "/", nil); a.code != http.StatusSeeOther {
		t.Fatalf("a refused save opened the session view: %d", a.code)
	}

	sharingOn(t, ctx, c, stand.URL+"/v1")
	if a := raw(c, http.MethodPost, "/setup/credential", credential); a.code/100 != 2 || a.to != "/" {
		t.Fatalf("the save answered %d %q, want the session view:\n%s", a.code, a.to, a.body)
	}
	home := raw(c, http.MethodGet, "/", nil)
	if home.code != http.StatusOK || strings.Contains(home.body, `id="setup-notice"`) {
		t.Fatalf("after the save / answered %d (notice shown: %v)", home.code, strings.Contains(home.body, `id="setup-notice"`))
	}
	if a := raw(c, http.MethodGet, "/setup", nil); a.code != http.StatusSeeOther || a.to != "/" {
		t.Fatalf("a ready product's /setup answered %d %q", a.code, a.to)
	}

	// The first answer: a session started with no model of its own, as the
	// product's new-session form starts one, runs on the saved provider, and
	// its answer comes back through the stand-in, which takes only the key.
	dir := filepath.Join(root, "workspace")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var ws struct {
		ID string `json:"id"`
	}
	s19JSON(t, c, "/workspaces", url.Values{"path": {dir}}, &ws)
	var created struct {
		Session string `json:"session"`
	}
	s19JSON(t, c, "/sessions", url.Values{"workspace": {ws.ID}, "requestId": {"first-run"}}, &created)
	sessionPath := "/sessions/" + url.PathEscape(created.Session)
	if code, body := c.send(http.MethodPost, sessionPath+"/prompt", url.Values{"text": {"first run hello"}, "requestId": {"first-run-1"}}, "application/json"); code/100 != 2 {
		t.Fatalf("the first prompt answered %d: %s", code, body)
	}
	var page string
	if !pollUntil(2*time.Minute, 500*time.Millisecond, func() bool {
		_, b := c.send(http.MethodGet, sessionPath, nil, "text/html")
		page = string(b)
		answers = append(answers, page)
		return strings.Contains(page, "uiset3 done")
	}) {
		t.Fatalf("the first answer never reached the session page:\n%s", page)
	}
	if authorized() == 0 {
		t.Fatal("the stand-in saw no request carrying the saved key")
	}

	// The choice persists: a new host on the same home serves the session view.
	if err := terminate(t, h); err != nil {
		t.Fatalf("stopping the first host: %v", err)
	}
	if !h.await(time.Minute) {
		t.Fatal("the first host did not stop")
	}
	_, again := start()
	if a := raw(again, http.MethodGet, "/", nil); a.code != http.StatusOK {
		t.Fatalf("after a restart / answered %d %q, want the session view", a.code, a.to)
	}

	for _, a := range append(answers, html.UnescapeString(strings.Join(answers, "\n"))) {
		if strings.Contains(a, key) {
			t.Fatal("an answer of the first-run flow carries the key")
		}
	}
}

var (
	sharingField   = regexp.MustCompile(`name="([^"]+)" value="([^"]*)"`)
	sharingAction  = regexp.MustCompile(`hx-put="([^"]+)"`)
	sharingHeaders = regexp.MustCompile(`hx-headers="([^"]+)"`)
)

// sharingOn sets the model-request endpoint and switches model requests on
// with the Data sharing section's own forms, posted as they post.
func sharingOn(t *testing.T, ctx context.Context, c *storageClient, endpoint string) {
	t.Helper()
	submit := func(elem, value string) {
		t.Helper()
		code, body := c.send(http.MethodGet, "/settings?section=sharing", nil, "text/html")
		start := strings.Index(string(body), ` id="`+elem+`" hx-put="`)
		if code != http.StatusOK || start < 0 {
			t.Fatalf("the sharing section (%d) has no form %s", code, elem)
		}
		part := string(body[start:])
		part = part[:strings.Index(part, "</form>")]
		fields := url.Values{}
		for _, m := range sharingField.FindAllStringSubmatch(part, -1) {
			fields.Set(m[1], html.UnescapeString(m[2]))
		}
		if value != "" {
			fields.Set("value", value)
		}
		var headers map[string]string
		action, hm := sharingAction.FindStringSubmatch(part), sharingHeaders.FindStringSubmatch(part)
		if action == nil || hm == nil || json.Unmarshal([]byte(html.UnescapeString(hm[1])), &headers) != nil {
			t.Fatalf("form %s has no action or headers: %s", elem, part)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, c.origin+html.UnescapeString(action[1]), strings.NewReader(fields.Encode()))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", c.origin)
		req.Header.Set("HX-Request", "true")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		if code, b := c.do(req, elem, ""); code != http.StatusOK {
			t.Fatalf("%s answered %d:\n%s", elem, code, b)
		}
	}
	submit("sharing-model-request-endpoint-form", endpoint)
	submit("sharing-model-request-switch", "")
}
