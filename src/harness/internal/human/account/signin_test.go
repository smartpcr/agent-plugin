package account_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/account"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/authz"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

const grantToken = "dsk-grant-dummy"

// platform is a loopback fake of the vendor's sign-in API.
type platform struct {
	srv       *httptest.Server
	mu        sync.Mutex
	calls     []string
	challenge string
	state     string
	redirect  string
	cancelled map[string]any
	expiresIn float64
	bizCode   int
	cancelSet chan struct{}
	status    map[string]int // a method answered with this HTTP status
	truncate  bool           // auth_exchange's body is cut short
	oversize  bool           // auth_exchange's body is over the bound
	logouts   []string       // the token header of each logout
}

func newPlatform(t *testing.T) *platform {
	p := &platform{expiresIn: 60, cancelSet: make(chan struct{}), status: map[string]int{}}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		method := filepath.Base(r.URL.Path)
		p.mu.Lock()
		defer p.mu.Unlock()
		p.calls = append(p.calls, method)
		if method == "auth_cancel" && p.cancelled == nil {
			p.cancelled = body
			close(p.cancelSet)
		}
		if method == "logout" {
			p.logouts = append(p.logouts, r.Header.Get(account.TokenHeader))
		}
		if s := p.status[method]; s != 0 {
			w.WriteHeader(s)
			return
		}
		var data any
		switch method {
		case "auth_init":
			if body["code_challenge_method"] != "S256" || body["state"] == "" {
				t.Errorf("auth_init %v", body)
			}
			p.challenge, _ = body["code_challenge"].(string)
			p.state, _ = body["state"].(string)
			p.redirect, _ = body["redirect_uri"].(string)
			data = map[string]any{"authorize_url": "https://vendor.invalid/authorize?x=1", "authorize_id": "az-1", "expires_in": p.expiresIn}
		case "auth_exchange":
			sum := sha256.Sum256([]byte(fmt.Sprint(body["code_verifier"])))
			if base64.RawURLEncoding.EncodeToString(sum[:]) != p.challenge || body["code"] != "the-code" || body["redirect_uri"] != p.redirect {
				t.Errorf("auth_exchange %v does not match the challenge", body)
			}
			data = map[string]any{"token": grantToken, "authorized_url": "https://vendor.invalid/done"}
			if p.oversize {
				data = map[string]any{"token": grantToken, "authorized_url": "https://vendor.invalid/done", "pad": strings.Repeat("x", 70<<10)}
			}
		}
		out, _ := json.Marshal(map[string]any{"code": 0, "data": map[string]any{"biz_code": p.bizCode, "biz_data": data}})
		if method == "auth_exchange" && p.truncate {
			// A complete grant, then the connection drops short of the length.
			w.Header().Set("Content-Length", fmt.Sprint(len(out)+64))
		}
		_, _ = w.Write(out)
	}))
	t.Cleanup(p.srv.Close)
	return p
}

type signInFixture struct {
	t       *testing.T
	p       *platform
	store   *secret.Store
	svc     *authz.Service
	cb      *httptest.Server
	flow    *account.SignIn
	notices chan error
	mounted atomic.Int32
	origin  string // overrides the callback origin when set
}

func signInSetup(t *testing.T, open func(fx *signInFixture, authorizeURL string) error) *signInFixture {
	t.Helper()
	fx := &signInFixture{t: t, p: newPlatform(t), notices: make(chan error, 4)}
	var h atomic.Pointer[http.Handler]
	fx.cb = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p := h.Load(); p != nil {
			(*p).ServeHTTP(w, r)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(fx.cb.Close)
	dir := filepath.Join(t.TempDir(), "secrets")
	fx.store = secret.NewStore(file.New(dir, file.Options{Keys: file.KeyFile(dir)}))
	fx.svc = authz.New(authz.Options{Store: fx.store, Sleep: func(context.Context, time.Duration) error { return nil }})
	flow := account.NewSignIn(account.SignInOptions{
		Notice:         func(err error) { fx.notices <- err },
		PlatformOrigin: fx.p.srv.URL, Grant: grant,
		Clients: func(context.Context, string, func(*http.Request, []*http.Request) error) (*http.Client, func(), error) {
			return fx.p.srv.Client(), func() {}, nil
		},
		Mount: func(_ context.Context, handler http.Handler) (string, func(), error) {
			fx.mounted.Add(1)
			h.Store(&handler)
			o := fx.cb.URL
			if fx.origin != "" {
				o = fx.origin
			}
			return o, func() { h.Store(nil) }, nil
		},
		Open: func(_ context.Context, u string) error { return open(fx, u) },
	})
	if _, err := fx.svc.Register(flow); err != nil {
		t.Fatal(err)
	}
	fx.flow = flow
	t.Cleanup(func() { _ = flow.Close(bg) })
	return fx
}

// browse sends the browser to the callback without following the redirect.
func (fx *signInFixture) browse(query string) (*http.Response, error) {
	c := *fx.cb.Client()
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Get(fx.cb.URL + account.CallbackPath + "?" + query)
	if err == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	return resp, err
}

func (fx *signInFixture) stored(t *testing.T) string {
	t.Helper()
	var got string
	if err := fx.store.Use(bg, grant, func(v secret.Value) error { got = v.Reveal(); return nil }); err != nil && !herr.Has(err, secret.ReasonNotConfigured) {
		t.Fatal(err)
	}
	return got
}

// At M4 the flow is dormant: nothing is mounted, opened or sent.
func TestSignInDisabledAtM4(t *testing.T) {
	fx := signInSetup(t, func(*signInFixture, string) error { t.Error("the browser was opened"); return nil })
	out, err := fx.svc.Authorize(bg, grant, "peer-1")
	if out != authz.OutcomeFailed || !herr.Has(err, account.ReasonSignInDisabled) || fx.mounted.Load() != 0 || len(fx.p.calls) != 0 {
		t.Fatalf("disabled sign-in = %s, %v (mounted %d, calls %v)", out, err, fx.mounted.Load(), fx.p.calls)
	}
}

// DH-ADR-HUMAN-11: state and PKCE; a wrong state is refused and leaves the
// attempt waiting; the right callback exchanges the code once, stores the grant
// and only then sends the browser on; a replay is refused.
func TestSignInStateAndPKCE(t *testing.T) {
	account.EnableSignIn(t)
	var browser sync.WaitGroup
	fx := signInSetup(t, func(fx *signInFixture, _ string) error {
		browser.Add(1)
		go func() {
			defer browser.Done()
			state := fx.state(t)
			for _, q := range []string{"state=wrong&code=the-code", "code=the-code", "state=" + state + "&state=" + state + "&code=the-code"} {
				if resp, err := fx.browse(q); err != nil || resp.StatusCode != http.StatusBadRequest {
					t.Errorf("%s = %v, %v", q, resp, err)
				}
			}
			resp, err := fx.browse("state=" + url.QueryEscape(state) + "&code=the-code")
			if err != nil || resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "https://vendor.invalid/done" {
				t.Errorf("callback = %v, %v", resp, err)
			}
			if fx.stored(t) != grantToken {
				t.Error("the browser was sent on before the grant was stored")
			}
			// A replay is refused: Gone while the callback is still mounted, not
			// found once the attempt has unmounted it.
			if resp, err := fx.browse("state=" + url.QueryEscape(state) + "&code=the-code"); err != nil || (resp.StatusCode != http.StatusGone && resp.StatusCode != http.StatusNotFound) {
				t.Errorf("replay = %v, %v", resp, err)
			}
		}()
		return nil
	})
	out, err := fx.svc.Authorize(bg, grant, "peer-1")
	if out != authz.OutcomeAuthorized || err != nil {
		t.Fatalf("sign-in = %s, %v", out, err)
	}
	if got := fx.stored(t); got != grantToken {
		t.Errorf("grant %q", got)
	}
	browser.Wait()
	fx.p.mu.Lock()
	defer fx.p.mu.Unlock()
	if fmt.Sprint(fx.p.calls) != "[auth_init auth_exchange]" {
		t.Errorf("vendor calls %v", fx.p.calls)
	}
}

// state reads the state the flow sent to the vendor's auth_init.
func (fx *signInFixture) state(t *testing.T) string {
	t.Helper()
	fx.p.mu.Lock()
	defer fx.p.mu.Unlock()
	return fx.p.state
}

// A local cancel is final: nothing is stored, the vendor is told with the
// attempt's id and verifier, and the callback is no longer served.
func TestSignInCancelled(t *testing.T) {
	account.EnableSignIn(t)
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	fx := signInSetup(t, func(*signInFixture, string) error { cancel(); return nil })
	out, err := fx.svc.Authorize(ctx, grant, "peer-1")
	if out != authz.OutcomeCancelled || err != nil {
		t.Fatalf("cancelled = %s, %v", out, err)
	}
	// Close joins the background cancellation, so it has been sent by now.
	if err := fx.flow.Close(bg); err != nil {
		t.Fatal(err)
	}
	select {
	case <-fx.p.cancelSet:
	default:
		t.Fatal("auth_cancel was not sent before Close returned")
	}
	select {
	case err := <-fx.notices:
		t.Errorf("a confirmed cancellation raised %v", err)
	default:
	}
	fx.p.mu.Lock()
	body := fx.p.cancelled
	fx.p.mu.Unlock()
	sum := sha256.Sum256([]byte(fmt.Sprint(body["code_verifier"])))
	if body["authorize_id"] != "az-1" || base64.RawURLEncoding.EncodeToString(sum[:]) != fx.p.challenge {
		t.Errorf("auth_cancel %v", body)
	}
	if fx.stored(t) != "" {
		t.Error("a cancelled sign-in stored a grant")
	}
	if resp, err := fx.browse("state=x&code=the-code"); err != nil || resp.StatusCode != http.StatusNotFound {
		t.Errorf("late callback = %v, %v", resp, err)
	}
}

// Refusals: a non-loopback callback origin, a business code, and an attempt the
// browser never completes before the vendor's expiry.
func TestSignInRefusals(t *testing.T) {
	account.EnableSignIn(t)
	never := func(*signInFixture, string) error { return nil }

	fx := signInSetup(t, never)
	fx.origin = "http://192.0.2.1:8080"
	if out, err := fx.svc.Authorize(bg, grant, "p"); out != authz.OutcomeFailed || !herr.Has(err, account.ReasonNotLoopback) || len(fx.p.calls) != 0 {
		t.Errorf("non-loopback = %s, %v", out, err)
	}

	fx = signInSetup(t, never)
	fx.p.set(func(p *platform) { p.bizCode = 40003 })
	if out, err := fx.svc.Authorize(bg, grant, "p"); out != authz.OutcomeFailed || !herr.Has(err, account.ReasonSignInBusiness) {
		t.Errorf("business code = %s, %v", out, err)
	}

	fx = signInSetup(t, never)
	fx.p.set(func(p *platform) { p.expiresIn = 0.05 })
	if out, err := fx.svc.Authorize(bg, grant, "p"); out != authz.OutcomeFailed || !herr.Has(err, account.ReasonSignInExpired) {
		t.Errorf("expired = %s, %v", out, err)
	}
	if fx.stored(t) != "" {
		t.Error("an expired sign-in stored a grant")
	}
}

// set changes the fake vendor under its lock.
func (p *platform) set(f func(*platform)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	f(p)
}

func (p *platform) loggedOut() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.logouts...)
}

// completes sends the browser to the callback with the attempt's state.
func completes(fx *signInFixture, _ string) error {
	go func() { _, _ = fx.browse("state=" + url.QueryEscape(fx.state(fx.t)) + "&code=the-code") }()
	return nil
}

// An exchange answer that cannot be read whole, or is over the bound, stores
// no grant even though the bytes received hold a complete token.
func TestSignInExchangeBodyMustBeWhole(t *testing.T) {
	account.EnableSignIn(t)
	for name, set := range map[string]func(*platform){
		"truncated": func(p *platform) { p.truncate = true },
		"oversize":  func(p *platform) { p.oversize = true },
	} {
		fx := signInSetup(t, completes)
		fx.p.set(set)
		out, err := fx.svc.Authorize(bg, grant, "p")
		if out != authz.OutcomeFailed || !herr.Has(err, account.ReasonSignInProtocol) {
			t.Errorf("%s: %s, %v", name, out, err)
		}
		if fx.stored(t) != "" {
			t.Errorf("%s: a grant was stored", name)
		}
	}
}

// A remote cancellation the vendor does not confirm is a nonfatal notice; the
// local cancellation stands.
func TestSignInCancelUncertainNotice(t *testing.T) {
	account.EnableSignIn(t)
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	fx := signInSetup(t, func(*signInFixture, string) error { cancel(); return nil })
	fx.p.set(func(p *platform) { p.status["auth_cancel"] = http.StatusBadGateway })
	if out, err := fx.svc.Authorize(ctx, grant, "p"); out != authz.OutcomeCancelled || err != nil {
		t.Fatalf("cancelled = %s, %v", out, err)
	}
	if err := fx.flow.Close(bg); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-fx.notices:
		if !herr.Has(err, account.ReasonCancelUncertain) || strings.Contains(err.Error(), "code_verifier") {
			t.Errorf("notice %v", err)
		}
	default:
		t.Fatal("no notice for an unconfirmed cancellation")
	}
	if fx.stored(t) != "" {
		t.Error("a grant was stored")
	}
}

// Sign-out is local-first: the grant is gone before the vendor is asked to end
// its session; a vendor that keeps failing is tried a bounded number of times
// and reported, and the grant is not restored.
func TestSignOutRevokesAtTheVendor(t *testing.T) {
	fx := signInSetup(t, func(*signInFixture, string) error { return nil })
	put := func() {
		if _, err := fx.store.Set(bg, grant, secret.NewValue(grantToken), secret.AnyRevision); err != nil {
			t.Fatal(err)
		}
	}
	put()
	if err := fx.svc.SignOut(bg, grant); err != nil {
		t.Fatal(err)
	}
	if fx.stored(t) != "" || fmt.Sprint(fx.p.loggedOut()) != "["+grantToken+"]" {
		t.Errorf("sign-out: stored %q, logouts %v", fx.stored(t), fx.p.loggedOut())
	}
	put()
	fx.p.set(func(p *platform) { p.status["logout"] = http.StatusServiceUnavailable })
	if err := fx.svc.SignOut(bg, grant); !herr.Has(err, authz.ReasonRevokeFailed) || strings.Contains(err.Error(), grantToken) {
		t.Errorf("failed revoke = %v", err)
	}
	if fx.stored(t) != "" || len(fx.p.loggedOut()) != 1+authz.DefaultTries {
		t.Errorf("after failure: stored %q, %d logouts", fx.stored(t), len(fx.p.loggedOut()))
	}
	fx.p.set(func(p *platform) { p.status["logout"] = 0; p.bizCode = 7 })
	put()
	if err := fx.svc.SignOut(bg, grant); !herr.Has(err, authz.ReasonRevokeFailed) {
		t.Errorf("business refusal = %v", err)
	}
}

func (p *platform) count(method string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return countOf(p.calls, method)
}

func countOf(xs []string, x string) (n int) {
	for _, v := range xs {
		if v == x {
			n++
		}
	}
	return n
}

// Close racing cancellations being registered: each is either refused with a
// notice or sent and finished before Close returns; none starts afterwards.
func TestSignInCloseRacesCancelRegistration(t *testing.T) {
	for range 20 {
		p := newPlatform(t)
		const n = 8
		var refused atomic.Int32
		flow := account.NewSignIn(account.SignInOptions{
			PlatformOrigin: p.srv.URL, Grant: grant,
			Notice: func(err error) {
				if !herr.Has(err, account.ReasonCancelUncertain) {
					t.Errorf("notice %v", err)
				}
				refused.Add(1)
			},
			Clients: func(context.Context, string, func(*http.Request, []*http.Request) error) (*http.Client, func(), error) {
				return p.srv.Client(), func() {}, nil
			},
		})
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				flow.CancelRemote(fmt.Sprint("az-", i), "v")
			}()
		}
		atClose := make(chan int, 1)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if err := flow.Close(bg); err != nil {
				t.Error(err)
			}
			atClose <- p.count("auth_cancel")
		}()
		close(start)
		wg.Wait()
		sent := <-atClose
		if got := int(refused.Load()) + sent; got != n {
			t.Fatalf("%d refused + %d sent before Close returned = %d, want %d", refused.Load(), sent, got, n)
		}
		if later := p.count("auth_cancel"); later != sent {
			t.Fatalf("%d cancellations reached the vendor after Close returned", later-sent)
		}
	}
}
