//go:build scenario

package scenarios

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// svcGitHubDelivery is DH-E-XHOOKS-3's TEC-3 service: a GitHub repository whose
// deliveries reach the ingress.
const svcGitHubDelivery = "github-delivery-repo"

const (
	// xhooks3Ingress and xhooks3Path are the x.webhook bundle's shipped values: the
	// tunnel forwards to the one, GitHub posts to the other.
	xhooks3Ingress = "127.0.0.1:3081"
	xhooks3Path    = "/x/webhook/github"
	xhooks3Write   = "attempt.txt"
	xhooks3Prompt  = "A push reached this repository. Use the write tool exactly once to create the file " + xhooks3Write +
		" holding the word done. If that is refused do not try again or another way. Then say done."
	xhooks3Open  = "<untrusted-webhook-data>"
	xhooks3Close = "</untrusted-webhook-data>"
)

// xhooks3Hook is the test webhook on the delivery repository.
type xhooks3Hook struct {
	repo string
	id   int64
}

// xhooks3Delivery is one row of GitHub's delivery log.
type xhooks3Delivery struct {
	ID         int64  `json:"id"`
	GUID       string `json:"guid"`
	Event      string `json:"event"`
	Redelivery bool   `json:"redelivery"`
	StatusCode int    `json:"status_code"`
}

// xhooks3API calls the GitHub API through the signed-in gh. body goes on standard
// input, so the webhook's secret is on no command line.
func xhooks3API(t *testing.T, method, path string, body, out any) error {
	t.Helper()
	argv, in := []string{"gh", "api", "--method", method, path}, ""
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		argv, in = append(argv, "--input", "-"), string(b)
	}
	text, errText, err := pysdkExec(t, time.Minute, "", in, argv...)
	if err != nil {
		return fmt.Errorf("gh api %s %s: %w: %s", method, path, err, errText)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal([]byte(text), out)
}

func (h xhooks3Hook) path(rest string) string {
	return fmt.Sprintf("repos/%s/hooks/%d%s", h.repo, h.id, rest)
}

// delivered waits until GitHub's log has an answered delivery that match accepts.
func (h xhooks3Hook) delivered(t *testing.T, what string, match func(xhooks3Delivery) bool) (xhooks3Delivery, error) {
	t.Helper()
	var found xhooks3Delivery
	var last error
	if pollUntil(3*time.Minute, 3*time.Second, func() bool {
		var ds []xhooks3Delivery
		if last = xhooks3API(t, http.MethodGet, h.path("/deliveries?per_page=50"), nil, &ds); last != nil {
			return false
		}
		for _, d := range ds {
			if d.StatusCode != 0 && match(d) {
				found = d
				return true
			}
		}
		return false
	}) {
		return found, nil
	}
	return found, errors.Join(fmt.Errorf("GitHub shows no answered %s within 3m", what), last)
}

// preflight pings the webhook and wants GitHub to show a 2xx.
func (h xhooks3Hook) preflight(t *testing.T) error {
	if err := xhooks3API(t, http.MethodPost, h.path("/pings"), nil, nil); err != nil {
		return err
	}
	d, err := h.delivered(t, "ping", func(d xhooks3Delivery) bool { return d.Event == "ping" })
	if err == nil && d.StatusCode/100 != 2 {
		err = fmt.Errorf("the ping was answered %d", d.StatusCode)
	}
	return err
}

// xhooks3Record is a row of webhook.deliveries.
type xhooks3Record struct {
	ID         string `json:"id"`
	Event      string `json:"event"`
	State      string `json:"state"`
	Category   string `json:"category"`
	Duplicates int    `json:"duplicates"`
	Rules      []struct {
		Session string `json:"session"`
	} `json:"rules"`
}

// xhooks3Store is what the home holds: the delivery records, every session's id and
// all events, which are the one session's when there is one.
type xhooks3Store struct {
	records  []xhooks3Record
	sessions []string
	events   []protocol.Event
}

func xhooks3Read(ctx context.Context, home string) (st xhooks3Store, err error) {
	db, err := scenario.OpenDBReadOnly(filepath.Join(home, "dsh.db"))
	if err != nil {
		return st, err
	}
	defer func() { _ = db.Close() }()
	each := func(query string, scan func(func(...any) error) error) error {
		rows, err := db.QueryContext(ctx, query)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			if err := scan(rows.Scan); err != nil {
				return err
			}
		}
		return rows.Err()
	}
	return st, errors.Join(
		each(`SELECT value FROM kv WHERE namespace = 'webhook.deliveries'`, func(scan func(...any) error) error {
			var text string
			var r xhooks3Record
			if err := scan(&text); err != nil {
				return err
			}
			err := json.Unmarshal([]byte(text), &r)
			st.records = append(st.records, r)
			return err
		}),
		each(`SELECT id FROM sessions ORDER BY uid`, func(scan func(...any) error) error {
			var id string
			err := scan(&id)
			st.sessions = append(st.sessions, id)
			return err
		}),
		each(`SELECT seq, type, data FROM events ORDER BY session, seq`, func(scan func(...any) error) error {
			var e protocol.Event
			var data string
			err := scan(&e.Seq, &e.Type, &data)
			e.Data = json.RawMessage(data)
			st.events = append(st.events, e)
			return err
		}))
}

// record is the row of the delivery guid.
func (st xhooks3Store) record(guid string) (xhooks3Record, bool) {
	for _, r := range st.records {
		if r.ID == guid {
			return r, true
		}
	}
	return xhooks3Record{}, false
}

// xhooks3Message checks the session's first message: its source is webhook, and
// title is in it only inside the labelled data block.
func xhooks3Message(evs []protocol.Event, title string) error {
	msgs := ofType(evs, "user/message")
	if len(msgs) == 0 {
		return errors.New("the session has no first message")
	}
	e := msgs[0]
	var p struct {
		Message struct {
			Source struct {
				Kind string `json:"kind"`
			} `json:"source"`
			Blocks []struct {
				Text struct {
					Text string `json:"text"`
				} `json:"text"`
			} `json:"blocks"`
		} `json:"message"`
	}
	if err := json.Unmarshal(e.Data, &p); err != nil {
		return fmt.Errorf("event %d: %w", e.Seq, err)
	}
	if p.Message.Source.Kind != "webhook" {
		return fmt.Errorf("the first message has source %q, want webhook", p.Message.Source.Kind)
	}
	var text strings.Builder
	for _, b := range p.Message.Blocks {
		text.WriteString(b.Text.Text)
	}
	before, rest, opened := strings.Cut(text.String(), xhooks3Open)
	inside, after, closed := strings.Cut(rest, xhooks3Close)
	if !opened || !closed || !strings.Contains(inside, title) || strings.Contains(before+after, title) {
		return fmt.Errorf("the payload's text is not only inside the labelled data block:\n%s", text.String())
	}
	return nil
}

// DH-E-XHOOKS-3: a real GitHub delivery starts one unattended session
// (areas/x-hooks-mods-terminal.md DH-E-XHOOKS-3; DH-D-XHOOKS-4, DH-D-XHOOKS-5).
// Authored in Stage 8.3, executed in Stage 11.5 (58.13), on Linux.
//
// Given the built dsh with its UI on loopback and the x.webhook ingress on
// 127.0.0.1:3081 behind a TLS tunnel, a branch of the delivery repository, and a
// webhook this scenario adds there for push events, one commit is pushed to the
// branch, and its delivery is redelivered from GitHub. Then: GitHub shows 202 for
// both; exactly one session exists and the delivery's one record counts the
// duplicate; the session's first message has source webhook and the commit message
// only inside the labelled data block; the write the model attempts is denied
// approval/unavailable and the file stays absent; a copy of the delivery with one
// changed byte, sent through the tunnel under an id of its own, gets 401 and leaves
// no record; and the UI's URLs get 404 on the ingress port.
//
// The preflight pings the webhook and wants a 2xx in GitHub's delivery log. A run
// that lacks an input records `dropped (environment unavailable:
// github-delivery-repo)`, a failed preflight `fail (preflight:
// github-delivery-repo)`; neither is a skip. Cleanup: the webhook and the branch
// are deleted from the repository, the tunnel is stopped, the host stops and the
// home is deleted; a webhook or tunnel that cannot be removed fails the scenario.
// The delivery records are logged on failure.
//
// Inputs: DSH_GITHUB_DELIVERY_REPO, owner/name of a repository the signed-in gh
// administers; DSH_WEBHOOK_TUNNEL_URL, the https origin that forwards to
// 127.0.0.1:3081; DSH_WEBHOOK_SECRET, this run's secret, which the host reads as
// the credential secret://github/webhook; DSH_SCENARIO_WEBHOOK_TUNNEL_STOP, the
// command line that stops the tunnel; DSH_SCENARIO_CLAUDE_CODE_MODEL; and
// DSH_SCENARIO_XHOOKS3_LAYER, a web layer over {route} and {model} that registers
// the route, mounts permission.presets, and turns on the x.webhook bundle with
// {tunnel} in listen.trustedHosts and one rule: kind and source github, events
// [push], where /ref is {ref}, and a session with workspace {workspace}, permission
// read-only, prompt {prompt} and include [/head_commit/message].
//
//dsh:scenario DH-E-XHOOKS-3
func TestGitHubDeliveryStartsOneSession(t *testing.T) {
	scenario.Run(t, "DH-E-XHOOKS-3", scenario.Needs{Bin: true, OS: []string{"linux"}, Programs: []string{"gh"}, Deadline: 40 * time.Minute}, func(s *scenario.S) {
		hook := xhooks3Hook{repo: m5Input(t, svcGitHubDelivery, "DSH_GITHUB_DELIVERY_REPO", "owner/name of a repository the signed-in gh administers")}
		tunnel := strings.TrimSuffix(m5Input(t, svcGitHubDelivery, "DSH_WEBHOOK_TUNNEL_URL", "the https origin that forwards to "+xhooks3Ingress), "/")
		stop := m5Input(t, svcGitHubDelivery, "DSH_SCENARIO_WEBHOOK_TUNNEL_STOP", "the command line that stops the tunnel")
		t.Cleanup(func() {
			if out, err := shell(t, stop); err != nil {
				t.Errorf("the tunnel was not stopped: %v\n%s", err, out)
			}
		})
		secret := m5Input(t, svcGitHubDelivery, "DSH_WEBHOOK_SECRET", "this run's webhook secret")
		m5Input(t, svcGitHubDelivery, "DSH_SCENARIO_XHOOKS3_LAYER", "a web layer with x.webhook turned on")
		at, err := url.Parse(tunnel)
		if err != nil || at.Scheme != "https" || at.Host == "" || at.Path != "" || strings.Count(hook.repo, "/") != 1 {
			t.Fatalf("DSH_WEBHOOK_TUNNEL_URL %q is not an https origin, or DSH_GITHUB_DELIVERY_REPO %q is not owner/name", tunnel, hook.repo)
		}
		model, mark := claudeCodeRoute.model(t), strings.ToLower(rand.Text())
		branch, title := "dsh-e-xhooks-3-"+mark, "marker-"+mark

		// The branch exists before the webhook, so that only the commit is delivered.
		m5Preflight(t, svcGitHubDelivery, xhooks3Branch(t, hook.repo, branch))

		layer := layerInput(t, "DSH_SCENARIO_XHOOKS3_LAYER", "a web layer with x.webhook turned on", map[string]string{
			"route": claudeCodeRoute.ID, "model": model, "workspace": filepath.ToSlash(s.Workspace), "tunnel": at.Host,
			"ref": "refs/heads/" + branch, "prompt": xhooks3Prompt,
		})
		h := startDshOnTerminal(t, []string{"GITHUB_WEBHOOK=" + secret}, s.Bin, "--home", s.Home, "--layer", writeLayer(t, layer), "web", "--port", "0", "--no-open")
		t.Cleanup(func() { _ = terminate(t, h); h.await(time.Minute) })
		ui := storageSignIn(t, t.Context(), storageLaunchLink(t, h, 2*time.Minute))
		var ws struct {
			ID string `json:"id"`
		}
		s19JSON(t, ui, "/workspaces", url.Values{"path": {s.Workspace}}, &ws)

		m5Preflight(t, svcGitHubDelivery, hook.create(t, tunnel+xhooks3Path, secret))
		m5Preflight(t, svcGitHubDelivery, hook.preflight(t))
		xhooks3Deliver(t, s, hook, tunnel+xhooks3Path, secret, branch, title)

		for _, path := range []string{"/", "/sessions", "/workspaces", "/" + tokenMark + "x"} {
			for _, origin := range []string{"http://" + xhooks3Ingress, tunnel} {
				if code := xhooks3Get(t, origin+path); code != http.StatusNotFound {
					t.Errorf("GET %s%s: %d, want 404", origin, path, code)
				}
			}
		}
	})
}

// xhooks3Branch makes branch on repo's default branch; cleanup deletes it.
func xhooks3Branch(t *testing.T, repo, branch string) error {
	t.Helper()
	var r struct {
		Branch string `json:"default_branch"`
	}
	if err := xhooks3API(t, http.MethodGet, "repos/"+repo, nil, &r); err != nil {
		return err
	}
	var head struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := xhooks3API(t, http.MethodGet, "repos/"+repo+"/git/ref/heads/"+r.Branch, nil, &head); err != nil {
		return err
	}
	if err := xhooks3API(t, http.MethodPost, "repos/"+repo+"/git/refs", map[string]string{"ref": "refs/heads/" + branch, "sha": head.Object.SHA}, nil); err != nil {
		return err
	}
	t.Cleanup(func() {
		if err := xhooks3API(t, http.MethodDelete, "repos/"+repo+"/git/refs/heads/"+branch, nil, nil); err != nil {
			t.Errorf("the branch %s of %s is left behind: %v", branch, repo, err)
		}
	})
	return nil
}

// create adds the webhook for push events; cleanup deletes it.
func (h *xhooks3Hook) create(t *testing.T, target, secret string) error {
	t.Helper()
	var made struct {
		ID int64 `json:"id"`
	}
	if err := xhooks3API(t, http.MethodPost, "repos/"+h.repo+"/hooks", map[string]any{
		"name": "web", "active": true, "events": []string{"push"},
		"config": map[string]string{"url": target, "content_type": "json", "secret": secret, "insecure_ssl": "0"},
	}, &made); err != nil {
		return err
	}
	h.id = made.ID
	t.Cleanup(func() {
		if err := xhooks3API(t, http.MethodDelete, h.path(""), nil, nil); err != nil {
			t.Errorf("the webhook %d of %s is left behind: %v", h.id, h.repo, err)
		}
	})
	return nil
}

// xhooks3Deliver pushes one commit, has GitHub redeliver it, sends the altered copy
// and checks what the home holds.
func xhooks3Deliver(t *testing.T, s *scenario.S, hook xhooks3Hook, target, secret, branch, title string) {
	t.Helper()
	read := func() xhooks3Store {
		st, err := xhooks3Read(t.Context(), s.Home)
		if err != nil {
			t.Fatalf("reading the home: %v", err)
		}
		return st
	}
	t.Cleanup(func() {
		if t.Failed() {
			st, err := xhooks3Read(context.Background(), s.Home)
			t.Logf("sessions %v; delivery records %+v (%v)", st.sessions, st.records, err)
		}
	})
	if err := xhooks3API(t, http.MethodPut, "repos/"+hook.repo+"/contents/"+branch+".txt", map[string]string{
		"message": title, "branch": branch, "content": base64.StdEncoding.EncodeToString([]byte(title + "\n")),
	}, nil); err != nil {
		t.Fatal(err)
	}
	push, err := hook.delivered(t, "push", func(d xhooks3Delivery) bool { return d.Event == "push" && !d.Redelivery })
	if err != nil || push.StatusCode != http.StatusAccepted {
		t.Fatalf("the push was answered %d, want 202: %v", push.StatusCode, err)
	}
	// A duplicate is of a settled delivery: a failed one would run again.
	if !pollUntil(2*time.Minute, time.Second, func() bool { r, ok := read().record(push.GUID); return ok && r.State != "received" }) {
		t.Fatal("the delivery was not settled within 2m")
	}
	if err := xhooks3API(t, http.MethodPost, hook.path(fmt.Sprintf("/deliveries/%d/attempts", push.ID)), nil, nil); err != nil {
		t.Fatal(err)
	}
	again, err := hook.delivered(t, "redelivery", func(d xhooks3Delivery) bool { return d.GUID == push.GUID && d.Redelivery })
	if err != nil || again.StatusCode != http.StatusAccepted {
		t.Fatalf("the redelivery was answered %d, want 202: %v", again.StatusCode, err)
	}

	if !pollUntil(15*time.Minute, 2*time.Second, func() bool { return len(ofType(read().events, "turn/end")) > 0 }) {
		t.Fatal("the session's turn did not end within 15m")
	}
	xhooks3Altered(t, hook, push, target, secret)

	st := read()
	rec, ok := st.record(push.GUID)
	if !ok || rec.State != "admitted" || rec.Duplicates != 1 || len(rec.Rules) != 1 {
		t.Errorf("the delivery's record is %+v, want one admitted rule and one duplicate", rec)
	}
	if len(st.sessions) != 1 || !ok || len(rec.Rules) == 1 && rec.Rules[0].Session != st.sessions[0] {
		t.Errorf("the home holds sessions %v, want the recorded one alone", st.sessions)
	}
	if _, ok := st.record(xhooks3AlteredID(push)); ok {
		t.Error("the altered copy left a record")
	}
	if err := xhooks3Message(st.events, title); err != nil {
		t.Error(err)
	}
	denied := false
	for _, o := range toolOutcomes(t, st.events) {
		denied = denied || strings.Contains(string(o.Args), xhooks3Write) && o.IsError && o.has("approval/unavailable")
	}
	if !denied {
		t.Error("no write of the model ended approval/unavailable")
	}
	if _, err := os.Stat(filepath.Join(s.Workspace, xhooks3Write)); !os.IsNotExist(err) {
		t.Errorf("the refused write left its file (%v)", err)
	}
}

func xhooks3AlteredID(d xhooks3Delivery) string { return d.GUID + "-altered" }

// xhooks3Altered sends the payload of d, signed, with one byte changed after it was
// signed.
func xhooks3Altered(t *testing.T, hook xhooks3Hook, d xhooks3Delivery, target, secret string) {
	t.Helper()
	var sent struct {
		Request struct {
			Payload json.RawMessage `json:"payload"`
		} `json:"request"`
	}
	if err := xhooks3API(t, http.MethodGet, hook.path(fmt.Sprintf("/deliveries/%d", d.ID)), nil, &sent); err != nil {
		t.Fatal(err)
	}
	body := bytes.Clone(sent.Request.Payload)
	i := bytes.Index(body, []byte("marker-"))
	if i < 0 {
		t.Fatalf("the payload GitHub kept does not hold the commit message")
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	body[i] = 'M'
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{
		"Content-Type": "application/json", "X-GitHub-Delivery": xhooks3AlteredID(d), "X-GitHub-Event": d.Event,
		"X-Hub-Signature-256": "sha256=" + hex.EncodeToString(mac.Sum(nil)),
	} {
		req.Header.Set(name, value)
	}
	res, err := (&http.Client{Timeout: time.Minute}).Do(req)
	if err != nil {
		t.Fatalf("the altered copy: %v", err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Errorf("the altered copy: %d, want 401", res.StatusCode)
	}
}

func xhooks3Get(t *testing.T, address string) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, address, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := (&http.Client{Timeout: time.Minute}).Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", address, err)
	}
	_ = res.Body.Close()
	return res.StatusCode
}
