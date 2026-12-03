package account

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/authz"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Reasons of the sign-in flow's failures.
const (
	ReasonSignInProtocol = herr.Reason("account/sign-in-protocol")
	ReasonSignInExpired  = herr.Reason("account/sign-in-expired")
	ReasonSignInBusiness = herr.Reason("account/sign-in-business")
	ReasonNotLoopback    = herr.Reason("account/callback-not-loopback")
	// ReasonCancelUncertain is the notice that the vendor may not have heard a
	// local cancellation; the cancellation itself stands.
	ReasonCancelUncertain = herr.Reason("account/cancel-uncertain")
)

// TokenHeader carries the grant to the vendor's account API.
const TokenHeader = "x-dsh-auth-token"

// DefaultCancelTimeout bounds one remote cancellation.
const DefaultCancelTimeout = 10 * time.Second

// CallbackPath is where the vendor sends the browser back.
const CallbackPath = "/oauth/callback"

// DefaultSignInTimeout bounds an attempt when the vendor names no shorter expiry.
const DefaultSignInTimeout = 10 * time.Minute

const maxPlatformBytes = 64 << 10

// signInEnabled gates SignIn.Authorize; it is SignInAvailable outside tests.
var signInEnabled = SignInAvailable

// SignInOptions are what the sign-in flow is built over.
type SignInOptions struct {
	// PlatformOrigin is the vendor's account API origin; Grant the record written.
	PlatformOrigin string
	Grant          secret.Ref
	// Clients hands out an egress client for one request to origin.
	Clients func(ctx context.Context, origin string, redirect func(*http.Request, []*http.Request) error) (*http.Client, func(), error)
	// Mount serves h at CallbackPath on the host's web server for the attempt's
	// lifetime and returns the loopback origin the browser reaches it at.
	Mount func(ctx context.Context, h http.Handler) (origin string, unmount func(), err error)
	// Open shows the vendor's page in the system browser.
	Open    func(ctx context.Context, url string) error
	Timeout time.Duration
	// CancelTimeout bounds one remote cancellation; 0 is DefaultCancelTimeout.
	CancelTimeout time.Duration
	// Notice receives a nonfatal account/cancel-uncertain when the vendor did not
	// confirm a remote cancellation; nil drops it.
	Notice func(error)
}

// SignIn is the vendor's system-browser sign-in (DH-ADR-HUMAN-11): state and
// PKCE (S256), a loopback callback, one code exchange, and local cancellation as
// final. It is an authz.Flow keyed by the grant record and stays dormant while
// sign-in is unavailable (M4-DIS-1).
//
// Remote cancellations run in the background under the flow's lifetime; Close
// stops admitting them, then joins those admitted.
type SignIn struct {
	o    SignInOptions
	life context.Context
	stop context.CancelFunc
	// mu orders admission (bg.Add) against closing, so no cancellation starts
	// once Close has begun waiting.
	mu     sync.Mutex
	closed bool
	bg     sync.WaitGroup
}

var (
	_ authz.Flow    = (*SignIn)(nil)
	_ authz.Revoker = (*SignIn)(nil)
)

// NewSignIn returns the flow.
func NewSignIn(o SignInOptions) *SignIn {
	if o.Timeout <= 0 {
		o.Timeout = DefaultSignInTimeout
	}
	if o.CancelTimeout <= 0 {
		o.CancelTimeout = DefaultCancelTimeout
	}
	life, stop := context.WithCancel(context.Background())
	return &SignIn{o: o, life: life, stop: stop}
}

// Close waits for pending remote cancellations until ctx ends, then abandons
// the rest; no new one starts afterwards.
func (s *SignIn) Close(ctx context.Context) error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	done := make(chan struct{})
	go func() { s.bg.Wait(); close(done) }()
	select {
	case <-done:
		s.stop()
		return nil
	case <-ctx.Done():
		s.stop()
		<-done
		return ctx.Err()
	}
}

// Revoke ends the vendor session of a grant already removed here
// (authz.Revoker); authz.Service.SignOut retries it a bounded number of times.
func (s *SignIn) Revoke(ctx context.Context, v secret.Value) error {
	return s.post(ctx, "/auth-api/v0/users/logout", "logout", nil, map[string]string{TokenHeader: v.Reveal()}, nil)
}

// Record is the grant the flow writes.
func (s *SignIn) Record() secret.Ref { return s.o.Grant }

// Authorize runs one attempt. Nothing is sent while sign-in is disabled.
func (s *SignIn) Authorize(ctx context.Context, a *authz.Attempt) error {
	if !signInEnabled {
		return herr.New(ReasonSignInDisabled, "vendor sign-in is not available in this release")
	}
	verifier, state := random(), random()
	sum := sha256.Sum256([]byte(verifier))
	cb := &callback{state: state, code: make(chan string, 1), done: make(chan string, 1)}
	origin, unmount, err := s.o.Mount(ctx, cb)
	if err != nil {
		return err
	}
	defer unmount()
	if !loopback(origin) {
		return herr.Newf(ReasonNotLoopback, "the callback origin %s is not a loopback address", origin)
	}
	redirectURI := strings.TrimSuffix(origin, "/") + CallbackPath
	ctx, cancel := context.WithTimeout(ctx, s.o.Timeout)
	defer cancel()
	defer cb.close("")

	var init struct {
		AuthorizeURL string  `json:"authorize_url"`
		AuthorizeID  string  `json:"authorize_id"`
		ExpiresIn    float64 `json:"expires_in"`
	}
	if err := s.call(ctx, "auth_init", map[string]any{
		"code_challenge": base64.RawURLEncoding.EncodeToString(sum[:]), "code_challenge_method": "S256",
		"state": state, "redirect_uri": redirectURI,
	}, &init); err != nil {
		return err
	}
	if u, err := url.Parse(init.AuthorizeURL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || init.AuthorizeID == "" || init.ExpiresIn <= 0 {
		return herr.New(ReasonSignInProtocol, "the vendor's sign-in start is malformed")
	}
	settled := false
	defer func() {
		if !settled {
			s.cancelRemote(init.AuthorizeID, verifier)
		}
	}()
	// Clamp before converting: a huge or +Inf expires_in would overflow time.Duration.
	// The outer context already caps the flow at s.o.Timeout.
	ctx, stop := context.WithTimeout(ctx, time.Duration(min(init.ExpiresIn, s.o.Timeout.Seconds())*float64(time.Second)))
	defer stop()
	if err := s.o.Open(ctx, init.AuthorizeURL); err != nil {
		return err
	}
	var code string
	select {
	case code = <-cb.code:
	case <-ctx.Done():
		return expired(ctx)
	}
	var ex struct {
		Token         string `json:"token"`
		AuthorizedURL string `json:"authorized_url"`
	}
	if err := s.call(ctx, "auth_exchange", map[string]any{"code": code, "code_verifier": verifier, "redirect_uri": redirectURI}, &ex); err != nil {
		return err
	}
	if ex.Token == "" || strings.ContainsFunc(ex.Token, func(r rune) bool { return r < 0x21 || r > 0x7e }) {
		return herr.New(ReasonSignInProtocol, "the vendor's grant is malformed")
	}
	if err := a.Commit(ctx, secret.NewValue(ex.Token)); err != nil {
		return err
	}
	settled = true
	if completionPage(ex.AuthorizedURL, init.AuthorizeURL, s.o.PlatformOrigin) {
		cb.close(ex.AuthorizedURL)
	} else {
		cb.close(completedLocally)
	}
	return nil
}

// completionPage reports whether the vendor's completion page is safe to
// redirect the browser to: https, no userinfo, and on the authorize URL's or
// the platform's host, so the loopback callback is never an open redirect.
func completionPage(to string, origins ...string) bool {
	u, err := url.Parse(to)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Host == "" || u.Opaque != "" {
		return false
	}
	for _, o := range origins {
		if v, err := url.Parse(o); err == nil && v.Host != "" && strings.EqualFold(v.Host, u.Host) {
			return true
		}
	}
	return false
}

func expired(ctx context.Context) error {
	if context.Cause(ctx) == context.DeadlineExceeded {
		return herr.New(ReasonSignInExpired, "the sign-in was not completed in time")
	}
	return ctx.Err()
}

// cancelRemote tells the vendor a cancelled attempt's code must not be
// exchanged; it never delays or reverses the local cancellation. A failure is
// reported as a notice.
func (s *SignIn) cancelRemote(id, verifier string) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		s.notice(herr.New(ReasonCancelUncertain, "the vendor was not told of the cancelled sign-in: the host is shutting down"))
		return
	}
	s.bg.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.bg.Done()
		ctx, cancel := context.WithTimeout(s.life, s.o.CancelTimeout)
		defer cancel()
		if err := s.call(ctx, "auth_cancel", map[string]any{"authorize_id": id, "code_verifier": verifier}, nil); err != nil {
			s.notice(herr.Wrap(ReasonCancelUncertain, err, "the vendor did not confirm the cancelled sign-in; it stays cancelled here"))
		}
	}()
}

func (s *SignIn) notice(err error) {
	if s.o.Notice != nil {
		s.o.Notice(err)
	}
}

// call posts to the vendor's sign-in API and decodes the business payload.
func (s *SignIn) call(ctx context.Context, method string, body, out any) error {
	return s.post(ctx, "/auth-api/v0/dsh/"+method, method, body, nil, out)
}

// post sends one request to the vendor's account API and decodes the business
// payload; a body that cannot be read whole is a failure, never a partial answer.
func (s *SignIn) post(ctx context.Context, path, method string, body any, headers map[string]string, out any) error {
	var payload []byte
	if body != nil {
		payload, _ = json.Marshal(body)
	}
	base := strings.TrimSuffix(s.o.PlatformOrigin, "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+path, bytes.NewReader(payload))
	if err != nil {
		return herr.Wrap(ReasonSignInProtocol, err, "build the request")
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client, release, err := s.o.Clients(ctx, base, CheckRedirect)
	if err != nil {
		return err
	}
	defer release()
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return expired(ctx)
		}
		return herr.Wrap(ReasonSignInProtocol, err, method+": no answer")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return herr.Newf(ReasonSignInProtocol, "%s: HTTP %d", method, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxPlatformBytes+1))
	if err != nil {
		if ctx.Err() != nil {
			return expired(ctx)
		}
		return herr.New(ReasonSignInProtocol, method+": the answer could not be read whole")
	}
	if len(data) > maxPlatformBytes {
		return herr.Newf(ReasonSignInProtocol, "%s: the answer is larger than %d bytes", method, maxPlatformBytes)
	}
	var env struct {
		Code *int `json:"code"`
		Data struct {
			BizCode *int            `json:"biz_code"`
			BizData json.RawMessage `json:"biz_data"`
		} `json:"data"`
	}
	if json.Unmarshal(data, &env) != nil || env.Code == nil || *env.Code != 0 || env.Data.BizCode == nil {
		return herr.Newf(ReasonSignInProtocol, "%s: the answer is malformed", method)
	}
	if *env.Data.BizCode != 0 {
		return herr.Newf(ReasonSignInBusiness, "%s: the vendor refused (business code %d)", method, *env.Data.BizCode)
	}
	if out != nil && json.Unmarshal(env.Data.BizData, out) != nil {
		return herr.Newf(ReasonSignInProtocol, "%s: the answer is malformed", method)
	}
	return nil
}

// callback takes one GET with exactly one matching state and one code, holds
// the browser until the attempt settles, then sends it to the vendor's
// completion page; any later or wrong request is refused.
type callback struct {
	state string
	code  chan string
	done  chan string

	mu     sync.Mutex
	taken  bool
	closed bool
}

func (c *callback) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	q := r.URL.Query()
	if r.Method != http.MethodGet || r.URL.Path != CallbackPath || len(q["state"]) != 1 || len(q["code"]) != 1 || q.Get("code") == "" ||
		subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(c.state)) != 1 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	c.mu.Lock()
	if c.taken || c.closed {
		c.mu.Unlock()
		w.WriteHeader(http.StatusGone)
		return
	}
	c.taken = true
	c.mu.Unlock()
	c.code <- q.Get("code")
	select {
	case to := <-c.done:
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		switch to {
		case "":
			_, _ = fmt.Fprint(w, "Sign-in did not complete. Close this tab and try again.")
		case completedLocally:
			_, _ = fmt.Fprint(w, "Sign-in complete. You can close this tab.")
		default:
			http.Redirect(w, r, to, http.StatusFound)
		}
	case <-r.Context().Done():
	}
}

// completedLocally settles a successful attempt whose completion page was not
// safe to redirect to; it can never be a valid URL.
const completedLocally = "\x00completed"

// close settles the held browser request once: to is the completion page,
// completedLocally a success without one, "" a failure.
func (c *callback) close(to string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.closed {
		c.closed = true
		c.done <- to
	}
}

func loopback(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "http" {
		return false
	}
	if u.Hostname() == "localhost" {
		return true
	}
	ip := net.ParseIP(u.Hostname())
	return ip != nil && ip.IsLoopback()
}

func random() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
