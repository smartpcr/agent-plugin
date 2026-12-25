// Package github receives GitHub webhooks (DH-D-XHOOKS-5, C217,
// x-hooks-mods-terminal.md §6.3). It mounts one path on x.webhook's dedicated
// listener. The X-Hub-Signature-256 of a request is checked over its raw bytes
// before anything reads them as JSON; only a delivery that passes reaches
// webhook.Runtime.
package github

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/webhook"
)

// Name is the component's catalogue name.
const Name = "x.webhook.github"

// Kind is the kind of its deliveries.
const Kind = "github"

// DefaultMaxBody bounds a request's body.
const DefaultMaxBody = 1 << 20

// The headers GitHub signs and names a delivery with.
const (
	headerSignature = "X-Hub-Signature-256"
	headerDelivery  = "X-GitHub-Delivery"
	headerEvent     = "X-GitHub-Event"
)

// Config is x.webhook.github's entry config.
type Config struct {
	// Source is the name rules match this endpoint by.
	Source string `json:"source"`
	// Path is the one URL path served, such as /x/webhook/github.
	Path string `json:"path"`
	// Secret is the credential that holds the webhook's secret. It is read again for
	// every request, so a changed secret applies at once.
	Secret secret.Ref `json:"secret"`
	// MaxBodyBytes is the largest body read; 1 MiB when 0.
	MaxBodyBytes int64 `json:"maxBodyBytes,omitempty"`
}

// Validate refuses a configuration that could not serve.
func (c Config) Validate() error {
	var errs []error
	if !webhook.ValidName(c.Source) {
		errs = append(errs, errors.New(Name+": source is 1 to 64 letters, digits, '.', '_' or '-'"))
	}
	if !strings.HasPrefix(c.Path, "/") || c.Path == "/" || path.Clean(c.Path) != c.Path {
		errs = append(errs, errors.New(Name+": path is an absolute URL path below /"))
	}
	if c.Secret == (secret.Ref{}) {
		errs = append(errs, errors.New(Name+": secret names no credential"))
	}
	if c.MaxBodyBytes < 0 {
		errs = append(errs, errors.New(Name+": maxBodyBytes is negative"))
	}
	return errors.Join(errs...)
}

// Component is x.webhook.github: the GitHub endpoint on the webhook ingress.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	if cfg.MaxBodyBytes == 0 {
		cfg.MaxBodyBytes = DefaultMaxBody
	}
	runtime, err := webhook.Key.Get(ctx)
	if err != nil {
		return err
	}
	ingress, err := webhook.IngressKey.Get(ctx)
	if err != nil {
		return err
	}
	secrets, err := secret.Key.Get(ctx)
	if err != nil {
		return err
	}
	secrets.Name(cfg.Secret)
	e := &endpoint{cfg: cfg, runtime: runtime, secrets: secrets, log: ctx.Logger().Errorf}
	return ingress.Mount(ctx, listen.Mount{
		Prefix:   cfg.Path,
		Classify: func(*http.Request) listen.Class { return listen.Callback },
		Serve:    e,
	})
}, cordis.WithInject(webhook.Key.Name(), webhook.IngressKey.Name(), secret.Key.Name()))

// Item is the component's catalogue entry.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config]()}
}

type endpoint struct {
	cfg     Config
	runtime webhook.Runtime
	secrets *secret.Store
	log     func(format string, args ...any)
}

func (e *endpoint) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != e.cfg.Path {
		reply(w, http.StatusNotFound, "not found")
		return
	}
	status, text := e.receive(w, r)
	switch status {
	case http.StatusMethodNotAllowed:
		w.Header().Set("Allow", http.MethodPost)
	case http.StatusRequestEntityTooLarge, http.StatusRequestTimeout:
		w.Header().Set("Connection", "close")
	case http.StatusTooManyRequests:
		w.Header().Set("Retry-After", strconv.Itoa(int(time.Hour/time.Second)))
	}
	reply(w, status, text)
}

func reply(w http.ResponseWriter, status int, text string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, text+"\n")
}

// receive checks one request and hands its delivery on. The answers are fixed
// texts: they never say what of a signature was wrong.
func (e *endpoint) receive(w http.ResponseWriter, r *http.Request) (int, string) {
	if r.Method != http.MethodPost {
		return http.StatusMethodNotAllowed, "use POST"
	}
	if t, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || t != "application/json" {
		return http.StatusUnsupportedMediaType, "the content type must be application/json"
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, e.cfg.MaxBodyBytes))
	var large *http.MaxBytesError
	if errors.As(err, &large) {
		return http.StatusRequestEntityTooLarge, "the body is too large"
	} else if errors.Is(err, os.ErrDeadlineExceeded) {
		return http.StatusRequestTimeout, "the body did not arrive in time"
	} else if err != nil {
		return http.StatusBadRequest, "the body could not be read"
	}
	id, okID := single(r.Header, headerDelivery)
	event, okEvent := single(r.Header, headerEvent)
	signatures := r.Header.Values(headerSignature)
	if !okID || !okEvent || len(signatures) > 1 {
		return http.StatusBadRequest, "a delivery header is missing or repeated"
	}
	valid := false
	err = e.secrets.Use(r.Context(), e.cfg.Secret, func(v secret.Value) error {
		if v.IsZero() {
			return errors.New("the webhook secret is empty")
		}
		valid = verify(v.Reveal(), body, strings.Join(signatures, ""))
		return nil
	})
	if err != nil {
		e.log("%s: the secret of source %q: %v", Name, e.cfg.Source, err)
		return http.StatusServiceUnavailable, "the webhook is not configured"
	}
	if !valid {
		return http.StatusUnauthorized, "the signature is not valid"
	}
	_, err = e.runtime.Dispatch(r.Context(), webhook.Delivery{Kind: Kind, Source: e.cfg.Source, ID: id, Event: event, Payload: body, ReceivedAt: time.Now()})
	switch {
	case err == nil:
		return http.StatusAccepted, "accepted"
	case errors.Is(err, webhook.ErrDelivery):
		return http.StatusBadRequest, "the delivery is not valid"
	case errors.Is(err, webhook.ErrRate):
		return http.StatusTooManyRequests, "too many deliveries"
	}
	e.log("%s: delivery %s of source %q: %v", Name, id, e.cfg.Source, err)
	return http.StatusServiceUnavailable, "the delivery could not be recorded"
}

// single is the value of a header sent exactly once.
func single(h http.Header, name string) (string, bool) {
	v := h.Values(name)
	return strings.Join(v, ""), len(v) == 1 && v[0] != ""
}
