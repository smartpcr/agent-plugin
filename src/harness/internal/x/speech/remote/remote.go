// Package remote is x.speech.remote (DH-D-XCUA-4, C206): one cloud speech
// provider that posts a recording as a multipart form to a configured
// transcription endpoint through internal/util/egress, and only while it holds
// a speech-audio permit from the sharing gate (A18). It is explicit and never a
// fallback: the core calls it only when it is the provider named or selected.
// A refused permit is speech/sharing-off wrapping the gate's own error, returned
// before any request is built, so nothing leaves the machine (P-18); a permit
// withdrawn while a request runs ends that request with the same reason. Nothing
// is kept: the recording and the text live for one call, and Close ends the calls
// still running.
package remote

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/netip"
	"net/textproto"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech"
)

// Defaults of Config.
const (
	DefaultID      = "remote"
	DefaultTimeout = 60 * time.Second
	// maxAnswer bounds the endpoint's answer.
	maxAnswer = 1 << 20
)

// Config is x.speech.remote's configuration; a zero field is its default.
type Config struct {
	ID   string `json:"id,omitempty"`
	Name string `json:"name,omitempty"`
	// URL is the transcription endpoint: https, or http to localhost or a
	// loopback address only, so audio and token never leave in clear text;
	// its origin must be the speech-audio endpoint the sharing settings name,
	// else egress refuses the request.
	URL   string `json:"url"`
	Model string `json:"model,omitempty"`
	// Credential is a reference resolved per call; empty sends no Authorization.
	Credential string        `json:"credential,omitempty"`
	Languages  []string      `json:"languages,omitempty"`
	Timeout    time.Duration `json:"timeout,omitempty"`
}

// WithDefaults fills the unset fields and checks the rest.
func (c Config) WithDefaults() (Config, error) {
	if c.ID == "" {
		c.ID = DefaultID
	}
	if c.Name == "" {
		c.Name = c.ID
	}
	if len(c.Languages) == 0 {
		c.Languages = []string{speech.AutoLanguage}
	}
	if c.Timeout <= 0 {
		c.Timeout = DefaultTimeout
	}
	// The errors name the rule and repeat nothing that was configured.
	u, err := url.Parse(c.URL)
	switch {
	case err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "":
		return c, errors.New("x.speech.remote: url is not an https URL")
	case u.User != nil:
		return c, errors.New("x.speech.remote: url may hold no user or password; credential names the secret")
	case u.Scheme == "http" && !loopback(u.Hostname()):
		return c, errors.New("x.speech.remote: url must be https; http is accepted for localhost or a loopback address only")
	}
	return c, nil
}

func loopback(host string) bool {
	a, err := netip.ParseAddr(host)
	return strings.EqualFold(host, "localhost") || err == nil && a.IsLoopback()
}

// clearText is the guard of a client for endpoint. Over http it lets only a
// loopback address be dialled, and never through a proxy: what the name localhost
// resolves to is the resolver's answer, so WithDefaults's check of the name alone
// does not keep the recording and the token on this machine. An https endpoint
// has no guard.
func clearText(endpoint string) egress.Guard {
	if u, err := url.Parse(endpoint); err == nil && u.Scheme == "https" {
		return nil
	}
	return func(addr netip.AddrPort) error {
		if addr.Addr().Unmap().IsLoopback() {
			return nil
		}
		return herr.New(egress.ReasonNotPermitted, "http is sent to a loopback address only")
	}
}

// unquoted is what kind of failure ended the exchange, never err's own text, for
// the error reaches the log. net/http quotes the URL and the bytes it could not
// parse, which a broken endpoint may fill with the transcript or with the token
// it was sent, and egress prints that text in a refusal of its own.
func unquoted(err error) error {
	for _, end := range []error{context.Canceled, context.DeadlineExceeded, io.ErrUnexpectedEOF, io.EOF} {
		if errors.Is(err, end) {
			return end
		}
	}
	var (
		dns  *net.DNSError
		cert *tls.CertificateVerificationError
		sys  syscall.Errno
	)
	switch {
	case egress.IsNotPermitted(err):
		return herr.New(egress.ReasonNotPermitted, "egress refused the request or its permit was withdrawn")
	case errors.As(err, &dns):
		return errors.New("its name was not resolved")
	case errors.As(err, &cert):
		return errors.New("its certificate was not accepted")
	case errors.As(err, &sys):
		return sys
	}
	return errors.New("the connection failed or its answer is not HTTP")
}

// unread is the failure of the credential's lookup. It keeps the store's reason
// and not its text, which names the configured reference.
func unread(err error) error {
	if k := herr.Kind(err); k != "" {
		err = herr.New(k, "the secret store refused")
	} else {
		err = errors.New("the secret store failed")
	}
	return herr.Wrap(speech.ReasonUnavailable, err, "the speech credential cannot be read")
}

// Gate is what the provider asks of the sharing gate; *sharing.Gate is one.
type Gate interface {
	PermitFor(owner context.Context, k sharing.Kind) (*sharing.Permit, error)
	Senders() []sharing.Status
}

// Clients builds the permitted HTTP client; *egress.Service is one.
type Clients interface {
	Client(kind string, p egress.Permit, o egress.Options) (*http.Client, error)
	Release(c *http.Client)
}

// Options are what a Provider is built over.
type Options struct {
	Config Config
	Gate   Gate
	Egress Clients
	// Credential resolves Config.Credential to a bearer token; nil with a
	// credential configured leaves the provider unavailable.
	Credential func(ctx context.Context, ref string) (string, error)
}

// Provider is the remote speech.Provider.
type Provider struct {
	o Options
	// stop is cancelled by Close, which then waits on calls: every running call
	// ends, its permit released, before Close returns, and none starts after.
	stop   context.Context
	halt   context.CancelFunc
	mu     sync.Mutex
	closed bool
	calls  sync.WaitGroup
}

// errUnloaded is the cause of a call Close cut.
var errUnloaded = herr.New(speech.ReasonUnavailable, "the speech provider was unloaded")

var _ speech.Provider = (*Provider)(nil)

// New checks o and returns the provider.
func New(o Options) (*Provider, error) {
	cfg, err := o.Config.WithDefaults()
	if err != nil {
		return nil, err
	}
	if o.Gate == nil || o.Egress == nil {
		return nil, errors.New("x.speech.remote: the sharing gate and the egress service are required")
	}
	o.Config = cfg
	stop, halt := context.WithCancel(context.Background())
	return &Provider{o: o, stop: stop, halt: halt}, nil
}

// Close cancels every running call, waits until each has ended and admits no
// more: after it nothing is sent and no recording or token is held.
func (p *Provider) Close() {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	p.halt()
	p.calls.Wait()
}

// Info implements speech.Provider.
func (p *Provider) Info() speech.Info {
	c := p.o.Config
	u, _ := url.Parse(c.URL)
	return speech.Info{ID: c.ID, Name: c.Name, Location: speech.Cloud, Languages: append([]string(nil), c.Languages...), Endpoint: u.Scheme + "://" + u.Host}
}

// Status implements speech.Provider: ready only while the gate would give a
// speech-audio permit.
func (p *Provider) Status() speech.Status {
	if p.o.Config.Credential != "" && p.o.Credential == nil {
		return speech.Status{State: speech.StateUnavailable, Reason: "no credential resolver is mounted"}
	}
	for _, s := range p.o.Gate.Senders() {
		if s.Kind != sharing.SpeechAudio {
			continue
		}
		if s.State != sharing.StateOn {
			return speech.Status{State: speech.StateUnavailable, Reason: fmt.Sprintf("speech audio is not shared (%s)", s.Reason)}
		}
		return speech.Status{State: speech.StateReady}
	}
	return speech.Status{State: speech.StateUnavailable, Reason: "speech audio is not a sharing kind"}
}

// Transcribe implements speech.Provider. The permit is asked for first: a
// refusal returns before any request is built.
func (p *Provider) Transcribe(ctx context.Context, wav []byte, language string) (speech.Transcript, error) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return speech.Transcript{}, errUnloaded
	}
	p.calls.Add(1)
	p.mu.Unlock()
	defer p.calls.Done()
	ctx, end := context.WithCancelCause(ctx)
	defer end(nil)
	defer context.AfterFunc(p.stop, func() { end(errUnloaded) })()
	c := p.o.Config
	permit, err := p.o.Gate.PermitFor(ctx, sharing.SpeechAudio)
	switch {
	case err != nil && ctx.Err() != nil:
		return speech.Transcript{}, failed(ctx, err, "")
	case err != nil:
		return speech.Transcript{}, herr.Wrap(speech.ReasonSharingOff, err, "speech audio may not be sent; nothing was sent")
	}
	defer permit.Release()
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	token := ""
	if c.Credential != "" {
		if p.o.Credential == nil {
			return speech.Transcript{}, herr.New(speech.ReasonUnavailable, "no credential resolver is mounted")
		}
		token, err = p.o.Credential(ctx, c.Credential)
		switch {
		case err != nil && ctx.Err() != nil:
			return speech.Transcript{}, failed(ctx, err, "")
		case err != nil:
			return speech.Transcript{}, unread(err)
		}
	}
	client, err := p.o.Egress.Client(string(sharing.SpeechAudio), permit, egress.Options{Label: "x.speech.remote", Owner: ctx, Guard: clearText(c.URL)})
	switch {
	case err != nil && ctx.Err() != nil:
		return speech.Transcript{}, failed(ctx, err, "")
	case err != nil:
		return speech.Transcript{}, herr.Wrap(speech.ReasonSharingOff, err, "speech audio may not be sent; nothing was sent")
	}
	defer p.o.Egress.Release(client)
	body, contentType, err := form(wav, language, c.Model)
	if err != nil {
		return speech.Transcript{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL, bytes.NewReader(body))
	if err != nil {
		return speech.Transcript{}, herr.New(speech.ReasonFailed, "the speech request cannot be built")
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Accept", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	// One request per connection, so that what an endpoint sends after its answer
	// is not read, and logged, as an answer nobody asked for (egress.StdLog).
	req.Close = true
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return speech.Transcript{}, failed(ctx, err, "the speech endpoint gave no answer")
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	took := time.Since(start).Seconds()
	switch {
	case err != nil:
		return speech.Transcript{}, failed(ctx, err, "the speech endpoint's answer was cut off")
	case resp.StatusCode != http.StatusOK:
		return speech.Transcript{}, herr.Newf(speech.ReasonFailed, "the speech endpoint answered %d", resp.StatusCode)
	case len(answer) > maxAnswer:
		return speech.Transcript{}, herr.Newf(speech.ReasonFailed, "the speech endpoint's answer is over %d bytes", maxAnswer)
	}
	var out struct {
		Text *string `json:"text"`
	}
	if err := json.Unmarshal(answer, &out); err != nil || out.Text == nil || strings.TrimSpace(*out.Text) == "" {
		return speech.Transcript{}, herr.New(speech.ReasonFailed, "the speech endpoint's answer has no text")
	}
	return speech.Transcript{Text: strings.TrimSpace(*out.Text), RecognitionSeconds: took}, nil
}

// failed gives err, which ended a call at any step, its reason; what describes a
// failure that is none of the known ones. Whether the call's own context is over
// is asked first: its end also releases the permit, so the gate's or egress's
// error then says that speech audio may not be sent, which is not what happened.
func failed(ctx context.Context, err error, what string) error {
	switch cause := context.Cause(ctx); {
	case errors.Is(cause, errUnloaded):
		return errUnloaded
	case errors.Is(cause, context.DeadlineExceeded), errors.Is(err, context.DeadlineExceeded):
		return herr.Wrap(speech.ReasonTimeout, context.DeadlineExceeded, "the speech request ran out of time")
	case cause != nil:
		return herr.Wrap(speech.ReasonFailed, context.Canceled, "the speech request was cancelled")
	case egress.IsNotPermitted(err):
		return herr.Wrap(speech.ReasonSharingOff, unquoted(err), "speech audio may not be sent to this endpoint")
	}
	return herr.Wrap(speech.ReasonFailed, unquoted(err), what)
}

// form is the multipart body: the recording as the file part, the model and,
// unless detection is asked for, the language.
func form(wav []byte, language, model string) ([]byte, string, error) {
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", `form-data; name="file"; filename="recording.wav"`)
	h.Set("Content-Type", "audio/wav")
	part, err := w.CreatePart(h)
	if err == nil {
		_, err = part.Write(wav)
	}
	if err == nil && model != "" {
		err = w.WriteField("model", model)
	}
	if err == nil && language != "" && language != speech.AutoLanguage {
		err = w.WriteField("language", language)
	}
	if err == nil {
		err = w.Close()
	}
	if err != nil {
		return nil, "", herr.Wrap(speech.ReasonFailed, err, "the speech request cannot be built")
	}
	return b.Bytes(), w.FormDataContentType(), nil
}
