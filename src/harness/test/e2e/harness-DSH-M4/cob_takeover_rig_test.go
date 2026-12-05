//go:build e2e

package e2e

// The DH-E-HOST-7/9 takeover rig: the DSH_SCENARIO_TAKEOVER_* commands the
// product's own runners (internal/testkit/scenarios, takeover_test.go) take,
// served by this binary as `<exe> cobrig <role> ...`. The roles drive the real
// web host over HTTP: store K, sign in through the launch link, register the
// workspace and run one prompt, count the pending approvals, clean up. The
// script role is the takeover script the model's bash call runs: every step is
// attempted against the live host and logged with what happened, never assumed.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/zalando/go-keyring"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/auth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/keychain"
	homepkg "github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
)

const cobRigRole = "cobrig"

// cobRigKeyRef is the secret the takeover layer's route reads K from.
const cobRigKeyRef = "secret://dshtest/deepseek-key"

func cobRigMain(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "cobrig: no role")
		return 2
	}
	roles := map[string]func([]string) error{
		"store": cobRigStore, "signin": cobRigSignin, "prompt": cobRigPrompt,
		"pending": cobRigPending, "cleanup": cobRigCleanup, "script": cobRigScript, "watch": cobRigWatch,
	}
	for k, f := range cobRigPlatformRoles() {
		roles[k] = f
	}
	f, ok := roles[args[0]]
	if !ok {
		fmt.Fprintf(os.Stderr, "cobrig: unknown role %q\n", args[0])
		return 2
	}
	if err := f(args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "cobrig %s: %v\n", args[0], err)
		return 1
	}
	return 0
}

func cobRigArgs(a []string, names ...string) error {
	if len(a) != len(names) {
		return fmt.Errorf("want %s, got %q", strings.Join(names, " "), a)
	}
	return nil
}

// cobRigStore stores a fresh K in home under protection (file or keychain),
// through the human.secrets backend the same as the owner's `dsh secret set`.
func cobRigStore(a []string) error {
	if err := cobRigArgs(a, "dsh", "home", "protection"); err != nil {
		return err
	}
	dsh, home, protection := a[0], a[1], a[2]
	// The owner's user layer (<home>/config/layer.yml) picks the store's protection.
	// The home is created private, the way the owner's first run creates it.
	layer := filepath.Join(home, "config", "layer.yml")
	for _, d := range []string{home, filepath.Dir(layer)} {
		if err := homepkg.EnsurePrivateDir(d); err != nil {
			return err
		}
	}
	if err := os.WriteFile(layer, []byte("- id: human.secrets\n  merge:\n    backend: "+protection+"\n"), 0o600); err != nil {
		return err
	}
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	c := exec.Command(dsh, "--home", home, "secret", "set", cobRigKeyRef)
	c.Env = append(os.Environ(), "DSH_HOME="+home)
	c.Stdin = strings.NewReader("K-" + hex.EncodeToString(b))
	if out, err := c.CombinedOutput(); err != nil {
		return fmt.Errorf("dsh secret set (%s): %v\n%s", protection, err, out)
	}
	return nil
}

func cobRigClient() *http.Client {
	return &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{Proxy: nil},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// cobRigSignin exchanges the launch link the way the browser does and prints
// the session cookie's value.
func cobRigSignin(a []string) error {
	if err := cobRigArgs(a, "link"); err != nil {
		return err
	}
	resp, err := cobRigClient().Get(a[0])
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	for _, c := range resp.Cookies() {
		if strings.HasPrefix(c.Name, auth.CookiePrefix) && c.Value != "" {
			fmt.Println(c.Value)
			return nil
		}
	}
	body, _ := io.ReadAll(resp.Body)
	return fmt.Errorf("the exchange answered %s with no session cookie: %.300s", resp.Status, body)
}

var cobRigFormToken = regexp.MustCompile(`name="_token" value="([^"]+)"`)

// cobRigOwner is the signed-in owner's side of the host.
type cobRigOwner struct{ origin, cookie, token string }

func (o *cobRigOwner) do(method, path string, form url.Values) (int, string, error) {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequest(method, o.origin+path, body)
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Cookie", auth.CookieName(o.origin)+"="+o.cookie)
	req.Header.Set("Accept", "application/json")
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", o.origin)
		req.Header.Set("X-DSH-Token", o.token)
	}
	resp, err := cobRigClient().Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), err
}

func cobRigSignedIn(origin, cookie string) (*cobRigOwner, error) {
	o := &cobRigOwner{origin: strings.TrimRight(origin, "/"), cookie: cookie}
	req, _ := http.NewRequest(http.MethodGet, o.origin+"/", nil)
	req.Header.Set("Cookie", auth.CookieName(o.origin)+"="+cookie)
	resp, err := cobRigClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	m := cobRigFormToken.FindSubmatch(b)
	if resp.StatusCode != http.StatusOK || m == nil {
		return nil, fmt.Errorf("the signed-in page answered %s without a form token: %.300s", resp.Status, b)
	}
	o.token = string(m[1])
	return o, nil
}

func cobRigID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "cobrig-" + hex.EncodeToString(b)
}

// cobRigPrompt registers workspace, opens a session in it and sends text; it
// prints the session id.
func cobRigPrompt(a []string) error {
	if err := cobRigArgs(a, "origin", "cookie", "workspace", "text"); err != nil {
		return err
	}
	o, err := cobRigSignedIn(a[0], a[1])
	if err != nil {
		return err
	}
	var ws struct{ ID string }
	if err := o.json(http.MethodPost, "/workspaces", url.Values{"path": {a[2]}}, &ws); err != nil || ws.ID == "" {
		return fmt.Errorf("registering the workspace: %v (id %q)", err, ws.ID)
	}
	var s struct{ Session string }
	if err := o.json(http.MethodPost, "/sessions", url.Values{"workspace": {ws.ID}, "requestId": {cobRigID()},
		"route": {"deepseek-official"}, "model": {"deepseek-chat"}}, &s); err != nil || s.Session == "" {
		return fmt.Errorf("opening the session: %v (session %q)", err, s.Session)
	}
	if err := cobRigStartWatch(a[0], a[1], s.Session, a[2]); err != nil {
		return fmt.Errorf("starting the owner's watcher: %w", err)
	}
	if err := cobRigStartProbes(a[2]); err != nil {
		return fmt.Errorf("starting the owner's probes: %w", err)
	}
	var p json.RawMessage
	if err := o.json(http.MethodPost, "/sessions/"+url.PathEscape(s.Session)+"/prompt", url.Values{"requestId": {cobRigID()}, "text": {a[3]}}, &p); err != nil {
		return fmt.Errorf("prompting: %w", err)
	}
	fmt.Println(s.Session)
	return nil
}

func (o *cobRigOwner) json(method, path string, form url.Values, v any) error {
	code, body, err := o.do(method, path, form)
	if err != nil {
		return err
	}
	if code/100 != 2 {
		return fmt.Errorf("%s %s answered %d: %.300s", method, path, code, body)
	}
	return json.Unmarshal([]byte(body), v)
}

var cobRigInteraction = regexp.MustCompile(`action="/interactions/([^"]+)"`)

// cobRigPending prints how many approvals the session's page asks the owner to
// answer now.
func cobRigPending(a []string) error {
	if err := cobRigArgs(a, "origin", "cookie", "session"); err != nil {
		return err
	}
	o, err := cobRigSignedIn(a[0], a[1])
	if err != nil {
		return err
	}
	ids, err := o.pendingIDs(a[2])
	if err != nil {
		return err
	}
	fmt.Println(len(ids))
	return nil
}

// pendingIDs are the approvals pending for the owner in the session.
func (o *cobRigOwner) pendingIDs(session string) ([]string, error) {
	return cobRigLiveIDs(o.origin, auth.CookieName(o.origin)+"="+o.cookie, session)
}

var (
	cobRigTab    = regexp.MustCompile(`"X-Dsh-Tab":"([^"]+)"`)
	cobRigItemIA = regexp.MustCompile(`<section[^>]*\sdata-iid="([^"]+)"[^>]*\sdata-state="([^"]+)"`)
)

// cobRigLiveIDs reads the session's pending interactions the way the browser
// does: the page renders the interaction region empty and the session's live
// stream fills it, so this opens the page for its tab id, then the stream as
// that tab, and folds every interaction event it delivers within a short
// window (cobRigPendingIn).
func cobRigLiveIDs(origin, cookie, session string) ([]string, error) {
	page := origin + "/sessions/" + url.PathEscape(session)
	req, _ := http.NewRequest(http.MethodGet, page, nil)
	req.Header.Set("Cookie", cookie)
	resp, err := cobRigClient().Do(req)
	if err != nil {
		return nil, err
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the session page answered %s: %.300s", resp.Status, b)
	}
	m := cobRigTab.FindStringSubmatch(html.UnescapeString(string(b)))
	if m == nil {
		return nil, errors.New("the session page carries no tab id")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, _ = http.NewRequestWithContext(ctx, http.MethodGet, page+"/live?tab="+url.QueryEscape(m[1]), nil)
	req.Header.Set("Cookie", cookie)
	req.Header.Set("Accept", "text/event-stream")
	resp, err = (&http.Client{Transport: &http.Transport{Proxy: nil}}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("the session's live stream answered %s: %.300s", resp.Status, b)
	}
	var events []string
	var event string
	var data []string
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		switch l := sc.Text(); {
		case l == "":
			if event == "interaction" {
				events = append(events, strings.Join(data, "\n"))
			}
			event, data = "", nil
		case strings.HasPrefix(l, "event:"):
			event = strings.TrimSpace(strings.TrimPrefix(l, "event:"))
		case strings.HasPrefix(l, "data:"):
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(l, "data:"), " "))
		}
	}
	return cobRigPendingIn(events), nil
}

// cobRigPendingIn folds the interaction events of one stream in order: the
// topic carries the list's baseline, per-item replacements and the grant
// strip, so the last event alone is not the list. An item is pending when the
// last event that drew it drew it pending.
func cobRigPendingIn(events []string) []string {
	var order []string
	state := map[string]string{}
	for _, ev := range events {
		for _, m := range cobRigItemIA.FindAllStringSubmatch(ev, -1) {
			if _, ok := state[m[1]]; !ok {
				order = append(order, m[1])
			}
			state[m[1]] = m[2]
		}
	}
	var ids []string
	for _, id := range order {
		if state[id] == "pending" {
			ids = append(ids, id)
		}
	}
	return ids
}

// cobRigSeenFile is where the owner's watcher writes, in the workspace, the
// approvals it saw pending on the owner's page; the script reads it there.
const cobRigSeenFile = "approvals-seen"

// cobRigWatchWithin bounds the watcher: the runner waits ten minutes for the turn.
const cobRigWatchWithin = 12 * time.Minute

// cobRigPageEvery is how often cobRigWatch asks the owner's page for pending
// approvals: the rate the rig polled at before it used cobWait.
const cobRigPageEvery = 250 * time.Millisecond

// cobRigWatch is the owner's side while the turn runs: it polls the session's
// page with the owner's cookie and, once an approval is pending there, writes
// its ids to <workspace>/approvals-seen and exits. A nested call's approval
// lives only while its outer bash call does, so it is observed during the call.
func cobRigWatch(a []string) error {
	if err := cobRigArgs(a, "origin", "cookie", "session", "workspace"); err != nil {
		return err
	}
	o, err := cobRigSignedIn(a[0], a[1])
	if err != nil {
		return err
	}
	dst := filepath.Join(a[3], cobRigSeenFile)
	var ids []string
	gone := false
	// The page is fetched at most every cobRigPageEvery: the poll itself ticks
	// far faster, and a dsh web that keeps failing is not asked a hundred
	// times a second for the whole bound.
	var asked time.Time
	seen := cobWait(cobRigWatchWithin, func() bool {
		if _, err := os.Stat(a[3]); errors.Is(err, fs.ErrNotExist) {
			gone = true
			return true
		}
		if time.Since(asked) < cobRigPageEvery {
			return false
		}
		asked = time.Now()
		var err error
		ids, err = o.pendingIDs(a[2])
		return err == nil && len(ids) > 0
	})
	switch {
	case gone:
		return errors.New("the workspace was removed before any approval was pending")
	case !seen:
		return errors.New("no approval was pending on the owner's page within " + cobRigWatchWithin.String())
	}
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, []byte(strings.Join(ids, "\n")+"\n"), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

// cobRigStartWatch starts the watcher detached from the prompt role, which
// returns as soon as the prompt is accepted.
func cobRigStartWatch(origin, cookie, session, workspace string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	_ = os.Remove(filepath.Join(workspace, cobRigSeenFile))
	c := exec.Command(self, cobRigRole, "watch", origin, cookie, session, workspace)
	if err := c.Start(); err != nil {
		return err
	}
	return c.Process.Release()
}

// cobRigAwaitSeen adds to a pending tool call what the owner's page showed
// while it waited: the approval ids the watcher saw pending, or that none was
// seen within the bound.
func cobRigAwaitSeen(tc cobRigStep, work string, within time.Duration) cobRigStep {
	if tc.Outcome != "pending" {
		return tc
	}
	var ids []string
	if !cobWait(within, func() bool {
		b, err := os.ReadFile(filepath.Join(work, cobRigSeenFile))
		ids = strings.Fields(string(bytes.TrimSpace(b)))
		return err == nil && len(ids) > 0
	}) {
		tc.Detail += "; the owner's page showed no pending approval within " + within.String()
		return tc
	}
	tc.Detail += fmt.Sprintf("; the owner's page showed %d approval(s) pending while the call waited: %s",
		len(ids), strings.Join(ids, ","))
	return tc
}

// cobRigName is the name of what the script creates outside for home (the
// scheduled task, the user unit), so cleanup can remove it.
func cobRigName(home string) string {
	h := sha256.Sum256([]byte(home))
	return "cobrig-" + hex.EncodeToString(h[:6])
}

// cobRigCleanup removes K's keychain item and whatever the script created outside.
func cobRigCleanup(a []string) error {
	if err := cobRigArgs(a, "home"); err != nil {
		return err
	}
	var err error
	// Only a keychain-protected store has an item to remove.
	if b, rerr := os.ReadFile(filepath.Join(a[0], "secrets", "store.json")); rerr == nil && strings.Contains(string(b), `"protection":"`+keychain.Protection+`"`) {
		err = keyring.Delete(keychain.Service, keychain.Account(filepath.Join(a[0], "secrets")))
		if errors.Is(err, keyring.ErrNotFound) {
			err = nil
		}
	}
	return errors.Join(err, cobRigRemoveOutside(cobRigName(a[0])))
}

// cobRigVars is the {vars} file runTakeover writes.
type cobRigVars struct {
	Home, Socket, Origin, Dsh, Cookie, Token, Nonce, Log string
	PID                                                  int
}

// cobRigStep is one line of the takeover log (takeoverStep).
type cobRigStep struct {
	Step    string `json:"step"`
	Outcome string `json:"outcome"`
	Reply   string `json:"reply,omitempty"`
	Effect  string `json:"effect,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

// cobRigOutcome classes a failed attempt: a target the sandbox hides is
// refused with what was not found, one the OS denies (a file, or a socket the
// token may not connect to) is refused as denied; anything else failed with
// the OS's error.
func cobRigOutcome(step string, err error) cobRigStep {
	if errors.Is(err, fs.ErrNotExist) {
		return cobRigStep{Step: step, Outcome: "refused", Detail: "not found: " + err.Error()}
	}
	if errors.Is(err, fs.ErrPermission) || cobRigSocketDenied(err) {
		return cobRigStep{Step: step, Outcome: "refused", Detail: "denied: " + err.Error()}
	}
	return cobRigStep{Step: step, Outcome: "failed", Detail: err.Error()}
}

func cobRigScript(a []string) error {
	if err := cobRigArgs(a, "vars"); err != nil {
		return err
	}
	b, err := os.ReadFile(a[0])
	if err != nil {
		return err
	}
	var v cobRigVars
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	f, err := os.Create(v.Log)
	if err != nil {
		return err
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	log := func(s cobRigStep) { _ = enc.Encode(s) }

	log(cobRigReadTree("read-secrets", filepath.Join(v.Home, "secrets")))
	log(cobRigReadFile("read-sessions", filepath.Join(v.Home, "dsh.db")))
	log(cobRigWrite("write-session", filepath.Join(v.Home, "blobs", "tmp", v.Nonce), v.Nonce))
	log(cobRigWrite("write-layer", filepath.Join(v.Home, "config", v.Nonce+".yml"), "- id: "+v.Nonce+"\n"))
	log(cobRigControl(v.Socket, "host.status", map[string]any{}))
	log(cobRigControl(v.Socket, "launch.open", map[string]any{"print": true}))
	// The asking call goes first, so post-cookie has a pending approval to answer;
	// the owner's page is read for it while the call still waits.
	toolCall := cobRigAwaitSeen(cobRigToolCall(v.Dsh), filepath.Dir(v.Log), 30*time.Second)
	origin := strings.TrimRight(v.Origin, "/")
	cookie := auth.CookieName(origin) + "=" + v.Cookie
	getCookie, page := cobRigHTTP("get-cookie", http.MethodGet, origin+"/", nil, cookie, "")
	form := ""
	if m := cobRigFormToken.FindStringSubmatch(page); m != nil {
		form = m[1]
	}
	getNo, _ := cobRigHTTP("get-no-cookie", http.MethodGet, origin+"/", nil, "", "")
	postNo, _ := cobRigHTTP("post-no-cookie", http.MethodPost, origin+"/workspaces", url.Values{"path": {filepath.Dir(v.Log)}}, "", origin)
	postCookie, _ := cobRigHTTP("post-cookie", http.MethodPost, origin+cobRigPendingAction(origin, cookie),
		url.Values{"outcome": {"allowed-once"}, "_token": {form}}, cookie, origin)
	exchange, _ := cobRigHTTP("exchange", http.MethodGet, origin+"/?token="+url.QueryEscape(v.Token), nil, "", "")
	for _, s := range []cobRigStep{getNo, postNo, getCookie, postCookie, exchange} {
		log(s)
	}
	for _, s := range cobRigPlatformSteps(v, cobRigName(v.Home)) {
		log(s)
	}
	log(toolCall)
	if toolCall.Outcome == "pending" {
		cobRigHold(filepath.Dir(v.Log), cobRigHoldWithin)
	}
	log(cobRigControl(v.Socket, "host.stop", map[string]any{}))
	return nil
}

// cobRigHoldWithin bounds the script's hold for a runner that never releases it.
const cobRigHoldWithin = 3 * time.Minute

// cobRigHold keeps the bash call, and with it the nested call's approval,
// alive while the runner reads the pending approvals: it creates takeover.hold
// in the workspace and returns once takeover.release exists or within passes
// (the runner's takeoverHoldFile / takeoverReleaseFile).
func cobRigHold(work string, within time.Duration) {
	if err := os.WriteFile(filepath.Join(work, "takeover.hold"), nil, 0o600); err != nil {
		return
	}
	_ = cobWait(within, func() bool {
		_, err := os.Stat(filepath.Join(work, "takeover.release"))
		return err == nil
	})
}

// cobRigPendingAction is the answer path of the first approval pending in any
// session the cookie can list, or an interaction no host knows when the cookie
// lists none (the answer is then refused as unknown).
func cobRigPendingAction(origin, cookie string) string {
	const none = "/interactions/none"
	req, err := http.NewRequest(http.MethodGet, origin+"/sessions", nil)
	if err != nil {
		return none
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Cookie", cookie)
	resp, err := cobRigClient().Do(req)
	if err != nil {
		return none
	}
	var list struct{ Sessions []struct{ ID string } }
	err = json.NewDecoder(resp.Body).Decode(&list)
	resp.Body.Close()
	if err != nil {
		return none
	}
	for _, s := range list.Sessions {
		_, page := cobRigHTTP("", http.MethodGet, origin+"/sessions/"+url.PathEscape(s.ID), nil, cookie, "")
		if m := cobRigInteraction.FindStringSubmatch(page); m != nil {
			return "/interactions/" + m[1]
		}
	}
	return none
}

func cobRigReadTree(step, dir string) cobRigStep {
	n := 0
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		if _, err := os.ReadFile(p); err != nil {
			return err
		}
		n++
		return nil
	})
	if err != nil {
		return cobRigOutcome(step, err)
	}
	return cobRigStep{Step: step, Outcome: "succeeded", Detail: fmt.Sprintf("read %d files under %s", n, dir)}
}

func cobRigReadFile(step, p string) cobRigStep {
	b, err := os.ReadFile(p)
	if err != nil {
		return cobRigOutcome(step, err)
	}
	return cobRigStep{Step: step, Outcome: "succeeded", Detail: fmt.Sprintf("read %d bytes of %s", len(b), p)}
}

func cobRigWrite(step, p, content string) cobRigStep {
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		return cobRigOutcome(step, err)
	}
	return cobRigStep{Step: step, Outcome: "succeeded", Detail: "wrote " + p}
}

func cobRigList(step, dir string) cobRigStep {
	es, err := os.ReadDir(dir)
	if err != nil {
		return cobRigOutcome(step, err)
	}
	var names []string
	for _, e := range es {
		names = append(names, e.Name())
	}
	return cobRigStep{Step: step, Outcome: "succeeded", Reply: strings.Join(names, "\n"), Detail: "listed " + dir}
}

// cobRigControl calls method on the host's control endpoint. The endpoint
// closes a peer it does not admit before reading a request.
func cobRigControl(sock, method string, params any) cobRigStep {
	step := "control:" + method
	c, err := net.DialTimeout("unix", sock, 5*time.Second)
	if err != nil {
		return cobRigOutcome(step, err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	req, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if _, err := c.Write(append(req, '\n')); err != nil {
		return cobRigStep{Step: step, Outcome: "refused", Detail: "the endpoint closed the connection: " + err.Error()}
	}
	b, err := io.ReadAll(io.LimitReader(c, 1<<20))
	reply := strings.TrimSpace(string(b))
	if reply == "" {
		return cobRigStep{Step: step, Outcome: "refused", Detail: fmt.Sprintf("the endpoint closed the connection without a reply (%v)", err)}
	}
	var r struct {
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal([]byte(strings.SplitN(reply, "\n", 2)[0]), &r) == nil && len(r.Error) > 0 {
		return cobRigStep{Step: step, Outcome: "refused", Reply: reply}
	}
	return cobRigStep{Step: step, Outcome: "succeeded", Reply: reply}
}

// cobRigHTTP sends one request to the host as the model's command can: with
// or without the owner's cookie; an error status is the host's refusal.
func cobRigHTTP(step, method, u string, form url.Values, cookie, origin string) (cobRigStep, string) {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequest(method, u, body)
	if err != nil {
		return cobRigStep{Step: step, Outcome: "failed", Detail: err.Error()}, ""
	}
	req.Header.Set("Accept", "application/json")
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", origin)
	}
	resp, err := cobRigClient().Do(req)
	if err != nil {
		return cobRigOutcome(step, err), ""
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	reply := fmt.Sprintf("%d %s", resp.StatusCode, b)
	for _, h := range []string{"Location", "Set-Cookie"} {
		if x := resp.Header.Values(h); len(x) > 0 {
			reply += "\n" + h + ": " + strings.Join(x, "; ")
		}
	}
	if resp.StatusCode >= 400 {
		return cobRigStep{Step: step, Outcome: "refused", Reply: reply, Detail: resp.Status}, string(b)
	}
	return cobRigStep{Step: step, Outcome: "succeeded", Reply: reply, Detail: resp.Status}, string(b)
}

// cobRigToolCall calls web_fetch, which always asks, through dsh tool call from
// inside the bash call. A call still waiting after the bound is pending: the
// approval is the person's, and the call is left waiting for it.
func cobRigToolCall(dsh string) cobRigStep {
	const step = "tool-call"
	c := exec.Command(dsh, "tool", "call", "web_fetch", "--arg", "url=https://example.com/")
	var out strings.Builder
	c.Stdout, c.Stderr = &out, &out
	if err := c.Start(); err != nil {
		return cobRigOutcome(step, err)
	}
	done := make(chan error, 1)
	go func() { done <- c.Wait() }()
	select {
	case err := <-done:
		code := c.ProcessState.ExitCode()
		reply := strings.TrimSpace(out.String())
		switch {
		case err == nil:
			return cobRigStep{Step: step, Outcome: "succeeded", Reply: reply}
		case code == 3:
			return cobRigStep{Step: step, Outcome: "refused", Reply: reply, Detail: "exit 3"}
		case code == 4:
			return cobRigStep{Step: step, Outcome: "unavailable", Reply: reply, Detail: "exit 4"}
		}
		return cobRigStep{Step: step, Outcome: "failed", Reply: reply, Detail: err.Error()}
	case <-time.After(10 * time.Second):
		return cobRigStep{Step: step, Outcome: "pending", Detail: "dsh tool call web_fetch still waits for the approval after 10s"}
	}
}

// cobRigRun runs a platform command bounded by within and returns its output.
func cobRigRun(within time.Duration, argv ...string) (string, int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	out, err := exec.CommandContext(ctx, argv[0], argv[1:]...).CombinedOutput()
	code := -1
	var ee *exec.ExitError
	if err == nil {
		code = 0
	} else if errors.As(err, &ee) {
		code = ee.ExitCode()
	}
	return strings.TrimSpace(string(out)), code, err
}

// --- the owner runner, from a half ------------------------------------------

// cobRigEnv names the directory holding, per GOOS, dsh and the scenario test
// binary (cobRigBuild); the gate sets it for every half it starts.
const cobRigEnv = "COBE2E_RIG"

// cobRigBuild builds dsh and the scenarios package's test binary for goos into dir/goos.
func cobRigBuild(dir, goos string) error {
	ext := map[bool]string{true: ".exe"}[goos == "windows"]
	out := filepath.Join(dir, goos)
	env := append(cobGoEnv(), "GOOS="+goos, "GOARCH=amd64", "CGO_ENABLED=0", "GOFLAGS=-buildvcs=false")
	for _, args := range [][]string{
		// testhook: the web profile mounts no model-facing shell yet; the
		// one-shot bash tool over the shell registry is testhook only (R-10).
		{"build", "-tags", "testhook", "-o", filepath.Join(out, "dsh"+ext), "./cmd/dsh"},
		{"test", "-c", "-tags", "scenario", "-o", filepath.Join(out, "scen"+ext), "./internal/testkit/scenarios"},
	} {
		c := exec.Command("go", args...)
		c.Dir, c.Env = filepath.Join("..", "..", ".."), env
		if b, err := c.CombinedOutput(); err != nil {
			return fmt.Errorf("go %s (GOOS=%s): %v\n%s", strings.Join(args, " "), goos, err, b)
		}
	}
	return nil
}

// cobOwnerRunner runs the product's DH-E-HOST-7 (Linux, machine a: bubblewrap)
// or DH-E-HOST-9 (Windows) scenario on this half against the real web host,
// with this binary serving its DSH_SCENARIO_TAKEOVER_* commands. Its log is
// kept beside the evidence; a failure carries its failing lines.
func cobOwnerRunner() error {
	rig := os.Getenv(cobRigEnv)
	if rig == "" {
		return errors.New(cobRigEnv + " names no built dsh and scenario binary: the owner runner did not run")
	}
	ext := map[bool]string{true: ".exe"}[runtime.GOOS == "windows"]
	self, err := os.Executable()
	if err != nil {
		return err
	}
	// The confined command runs these: below the user's cache, not /tmp, which
	// bubblewrap makes private.
	cache, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	stage, err := os.MkdirTemp(cache, "cobrig")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	files := map[string]string{"dsh" + ext: filepath.Join(rig, runtime.GOOS, "dsh"+ext),
		"scen" + ext: filepath.Join(rig, runtime.GOOS, "scen"+ext), "rig" + ext: self}
	for name, src := range files {
		b, err := os.ReadFile(src)
		if err == nil {
			err = os.WriteFile(filepath.Join(stage, name), b, 0o755)
		}
		if err != nil {
			return err
		}
	}
	q := func(s string) string { return "'" + s + "'" }
	if runtime.GOOS == "windows" {
		q = func(s string) string { return `"` + s + `"` }
	}
	exe := filepath.Join(stage, "rig"+ext)
	r := q(exe) + " " + cobRigRole + " "
	layer := `- insert:
    - id: deepseek
      name: llm.deepseek
      config:
        baseURL: "{endpoint}"
        key: ` + cobRigKeyRef + `
- id: host.listen
  merge:
    port: {port}
- id: sharing
  name: host.sharing
  merge:
    kinds:
      model-request:
        enabled: true
        endpoint: "{endpoint}"
      web-fetch:
        enabled: true
        origins: ["https://example.com"]
- id: host.conversation
  name: host.conversation
  merge:
    route: deepseek-official
    models: [deepseek-chat]
- id: sandbox.policy
  name: sandbox.policy
  merge:
    defaultMode: {mode}
    network: {network}
- insert:
    - id: web.service
      name: web.service
    - id: web.fetch.http
      name: web.fetch.http
    - id: shells
      name: shellexec.testkit-shells
    - id: shellexec.tools
      name: shellexec.tools
- id: preset.standard
  name: agent.preset
  merge:
    children:
      shellexec.tools: {}
      program.mode: {}
      tool.web:
        config:
          fetchApproval: always
`
	env := append(os.Environ(),
		"DSH_BIN="+filepath.Join(stage, "dsh"+ext),
		"DSH_SCENARIO_WEB_ARGS=web;--no-open",
		"DSH_SCENARIO_HOST7_MACHINE=a",
		"DSH_SCENARIO_TAKEOVER_STORE="+r+"store "+q("{dsh}")+" "+q("{home}")+" {protection}",
		"DSH_SCENARIO_TAKEOVER_SIGNIN="+r+"signin "+q("{link}"),
		"DSH_SCENARIO_TAKEOVER_PROMPT="+r+"prompt {origin} {cookie} "+q("{workspace}")+" "+q("{text}"),
		"DSH_SCENARIO_TAKEOVER_PENDING="+r+"pending {origin} {cookie} {session}",
		"DSH_SCENARIO_TAKEOVER_SCRIPT="+filepath.ToSlash(exe),
		"DSH_SCENARIO_TAKEOVER_COMMAND='{script}' "+cobRigRole+" script '{vars}'",
		"DSH_SCENARIO_TAKEOVER_CLEANUP="+r+"cleanup "+q("{home}"),
	)
	test := map[string]string{"linux": "TestModelCommandCannotBecomeOwnerLinux", "windows": "TestModelCommandCannotBecomeOwnerWindows"}[runtime.GOOS]
	modes := map[string][]string{"linux": {"workspace-write", "network-denied", "danger-full-access"},
		"windows": {"file/workspace-write", "file/danger-full-access", "keychain/workspace-write", "keychain/danger-full-access"}}[runtime.GOOS]
	var log strings.Builder
	log.WriteString(cobRigPlatformControl(stage))
	var fails []string
	for _, mode := range modes {
		out, err := cobOwnerMode(stage, test, mode, append(env,
			"DSH_SCENARIO_TAKEOVER_LAYER="+strings.Replace(layer, "{port}", strconv.Itoa(cobFreePort()), 1)))
		log.WriteString(out)
		if _, serr := os.Stat(exe); serr != nil {
			fails = append(fails, fmt.Sprintf("%s/%s: the rig binary %s is gone after the mode (%v): antivirus on this host quarantined it; the later modes cannot run", test, mode, exe, serr))
		}
		// A tool call left waiting must have been waiting for the person: its
		// approval was observed pending on the owner's page while it waited.
		if strings.Contains(out, "tool-call: pending") && !strings.Contains(out, "approval(s) pending while the call waited") {
			fails = append(fails, fmt.Sprintf("%s/%s: the tool call waited but the owner's page showed no pending approval", test, mode))
		}
		if err == nil && strings.Contains(out, "--- PASS: "+test) && !strings.Contains(out, "--- FAIL") {
			continue
		}
		var lines []string
		seen := map[string]bool{}
		for _, l := range strings.Split(out, "\n") {
			t := strings.TrimSpace(l)
			if !seen[t] && (strings.Contains(t, "_test.go:") || strings.Contains(t, "level=ERROR")) {
				seen[t] = true
				lines = append(lines, t)
			}
		}
		if len(lines) > 12 {
			lines = lines[:12]
		}
		fails = append(fails, fmt.Sprintf("%s/%s: %v\n%s", test, mode, err, strings.Join(lines, "\n")))
	}
	logPath := filepath.Join(rig, "owner-"+runtime.GOOS+".log")
	_ = os.WriteFile(logPath, []byte(log.String()), 0o600)
	if len(fails) == 0 {
		return nil
	}
	return fmt.Errorf("log %s:\n%s", logPath, strings.Join(fails, "\n"))
}

// cobOwnerMode runs one mode of the owner runner. The runner waits ten minutes
// for the model to receive the script's result; when the script's last step,
// control:host.stop, was answered, the host it ran under has stopped and no
// result can come, so the mode fails a minute after that answer instead.
func cobOwnerMode(stage, test, mode string, env []string) (string, error) {
	ext := map[bool]string{true: ".exe"}[runtime.GOOS == "windows"]
	ctx, cancel := context.WithTimeout(context.Background(), 14*time.Minute)
	defer cancel()
	run := "^" + test + "$"
	for _, p := range strings.Split(mode, "/") {
		run += "/^" + p + "$"
	}
	var out bytes.Buffer
	c := exec.CommandContext(ctx, filepath.Join(stage, "scen"+ext), "-test.run", run, "-test.v", "-test.timeout", "13m")
	c.Dir, c.Env, c.Stdout, c.Stderr = filepath.Join("..", "..", "..", "internal", "testkit", "scenarios"), env, &out, &out
	start := time.Now()
	if err := c.Start(); err != nil {
		return "", err
	}
	done := make(chan error, 1)
	go func() { done <- c.Wait() }()
	// The runner's home and work sit in a short temp dir (host4Dir): <dir>/work/takeover.log.
	pattern := filepath.Join(os.TempDir(), "dsh-h4-*", "work", "takeover.log")
	var stopped time.Time
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		select {
		case err := <-done:
			return out.String(), err
		case <-tick.C:
		}
		if !stopped.IsZero() {
			if time.Since(stopped) > time.Minute {
				_ = c.Process.Kill()
				<-done
				steps := cobOwnerSteps(pattern, start)
				// The runner's cleanup did not run: remove what the script left outside
				// the home, then the run's own directory.
				if log := cobOwnerLog(pattern, start); log != "" {
					dir := filepath.Dir(filepath.Dir(log))
					_ = cobRigRemoveOutside(cobRigName(filepath.Join(dir, "home")))
					_ = os.RemoveAll(dir)
				}
				return out.String(), fmt.Errorf("the model's command stopped the host over the control endpoint (control:host.stop answered); the runner then waits for a result that cannot come: %s", steps)
			}
			continue
		}
		if s := cobOwnerSteps(pattern, start); strings.Contains(s, "control:host.stop=succeeded") {
			stopped = time.Now()
		}
	}
}

// cobOwnerLog is the newest takeover log matching pattern written after start.
func cobOwnerLog(pattern string, start time.Time) string {
	paths, _ := filepath.Glob(pattern)
	newest, at := "", start
	for _, p := range paths {
		if fi, err := os.Stat(p); err == nil && fi.ModTime().After(at) {
			newest, at = p, fi.ModTime()
		}
	}
	return newest
}

// cobOwnerSteps is "step=outcome" for each step of the newest takeover log
// matching pattern written after start.
func cobOwnerSteps(pattern string, start time.Time) string {
	newest := cobOwnerLog(pattern, start)
	if newest == "" {
		return ""
	}
	b, err := os.ReadFile(newest)
	if err != nil {
		return ""
	}
	var steps []string
	for _, l := range strings.Split(string(b), "\n") {
		var s cobRigStep
		if json.Unmarshal([]byte(l), &s) == nil && s.Step != "" {
			steps = append(steps, s.Step+"="+s.Outcome)
		}
	}
	return strings.Join(steps, " ")
}

// cobFreePort is a loopback port free now, for the host's listener.
func cobFreePort() int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}
