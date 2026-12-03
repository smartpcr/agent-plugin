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
}

func newPlatform(t *testing.T) *platform {
	p := &platform{expiresIn: 60, cancelSet: make(chan struct{})}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		method := filepath.Base(r.URL.Path)
		p.mu.Lock()
		defer p.mu.Unlock()
		p.calls = append(p.calls, method)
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
		case "auth_cancel":
			p.cancelled = body
			close(p.cancelSet)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"biz_code": p.bizCode, "biz_data": data}})
	}))
	t.Cleanup(p.srv.Close)
	return p
}

type signInFixture struct {
	p       *platform
	store   *secret.Store
	svc     *authz.Service
	cb      *httptest.Server
	mounted atomic.Int32
	origin  string // overrides the callback origin when set
}

func signInSetup(t *testing.T, open func(fx *signInFixture, authorizeURL string) error) *signInFixture {
	t.Helper()
	fx := &signInFixture{p: newPlatform(t)}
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
	fx.svc = authz.New(authz.Options{Store: fx.store})
	flow := account.NewSignIn(account.SignInOptions{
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
	select {
	case <-fx.p.cancelSet:
	case <-time.After(5 * time.Second):
		t.Fatal("auth_cancel was not sent")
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
	fx.p.bizCode = 40003
	if out, err := fx.svc.Authorize(bg, grant, "p"); out != authz.OutcomeFailed || !herr.Has(err, account.ReasonSignInBusiness) {
		t.Errorf("business code = %s, %v", out, err)
	}

	fx = signInSetup(t, never)
	fx.p.expiresIn = 0.05
	if out, err := fx.svc.Authorize(bg, grant, "p"); out != authz.OutcomeFailed || !herr.Has(err, account.ReasonSignInExpired) {
		t.Errorf("expired = %s, %v", out, err)
	}
	if fx.stored(t) != "" {
		t.Error("an expired sign-in stored a grant")
	}
}
