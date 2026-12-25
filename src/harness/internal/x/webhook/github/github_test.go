package github

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/webhooksender"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/webhook"
)

// The example GitHub publishes with its signature documentation.
const (
	docKey  = "It's a Secret to Everybody"
	docBody = "Hello, World!"
	docSign = "sha256=757107ea0eb2509fc211221cce984b8a37570b6d7586c22c46f4379c8b043e17"
)

// DH-T-OCTOKITWEBHOOKS-1.
func TestVerify(t *testing.T) {
	digits := strings.TrimPrefix(docSign, "sha256=")
	for name, c := range map[string]struct {
		key, body, signature string
		want                 bool
	}{
		"published example": {docKey, docBody, docSign, true},
		"upper-case digits": {docKey, docBody, "sha256=" + strings.ToUpper(digits), true},
		"changed body":      {docKey, "Hello, World?", docSign, false},
		"changed secret":    {docKey + "!", docBody, docSign, false},
		"empty secret":      {"", docBody, webhooksender.Sign("", []byte(docBody)), false},
		"sha1":              {docKey, docBody, "sha1=" + digits[:40], false},
		"no algorithm":      {docKey, docBody, digits, false},
		"short":             {docKey, docBody, docSign[:len(docSign)-2], false},
		"long":              {docKey, docBody, docSign + "00", false},
		"not hexadecimal":   {docKey, docBody, "sha256=" + strings.Repeat("zz", 32), false},
		"missing":           {docKey, docBody, "", false},
	} {
		if got := verify(c.key, []byte(c.body), c.signature); got != c.want {
			t.Errorf("%s: %t, want %t", name, got, c.want)
		}
	}
}

// DH-T-OCTOKITWEBHOOKS-1: only the one right signature of a body verifies.
func FuzzVerify(f *testing.F) {
	f.Add(docKey, []byte(docBody), docSign)
	f.Add("k", []byte("{}"), "sha256=")
	f.Fuzz(func(t *testing.T, key string, body []byte, signature string) {
		want := key != "" && strings.HasPrefix(signature, "sha256=") && strings.ToLower(signature) == webhooksender.Sign(key, body)
		if got := verify(key, body, signature); got != want {
			t.Errorf("verify(%q, %q, %q) = %t, want %t", key, body, signature, got, want)
		}
	})
}

type fakeRuntime struct {
	webhook.Runtime
	got []webhook.Delivery
	err error
}

func (f *fakeRuntime) Dispatch(_ context.Context, d webhook.Delivery) (bool, error) {
	f.got = append(f.got, d)
	return f.err == nil, f.err
}

// DH-T-OCTOKITWEBHOOKS-2 and the order of the answers: a request is refused at the
// first check it fails, and only a verified one reaches the runtime, the one place
// its body is read as JSON.
func TestAnswers(t *testing.T) {
	stored := "k1"
	run := &fakeRuntime{}
	e := &endpoint{
		cfg:     Config{Source: "s", Path: "/hook", Secret: secret.MustParse("secret://s/hook"), MaxBodyBytes: 64},
		runtime: run, log: t.Logf,
		secrets: secret.NewStore(secret.EnvSource(func(string) (string, bool) { return stored, stored != "none" })),
	}
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)
	send := webhooksender.Sender{URL: srv.URL + "/hook", Secret: "k1"}
	post := func(d webhooksender.Delivery) webhooksender.Reply {
		t.Helper()
		res, err := send.Send(t.Context(), d)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	base := webhooksender.Delivery{ID: "d", Event: "push", Body: []byte(`{}`)}
	header := func(name string, values ...string) http.Header { return http.Header{name: values} }
	for _, c := range []struct {
		name   string
		change func(*webhooksender.Delivery)
		want   int
	}{
		{"get", func(d *webhooksender.Delivery) {
			d.Method = http.MethodGet
			d.Header = header("Content-Type", "text/plain")
		}, 405},
		{"form", func(d *webhooksender.Delivery) {
			d.Header = header("Content-Type", "application/x-www-form-urlencoded")
			d.Body = webhooksender.Oversized(65)
		}, 415},
		{"oversized", func(d *webhooksender.Delivery) { d.Body, d.ID = webhooksender.Oversized(65), "" }, 413},
		{"at the bound", func(d *webhooksender.Delivery) { d.Body = webhooksender.Oversized(64) }, 202},
		{"no id", func(d *webhooksender.Delivery) { d.ID, d.Signature = "", webhooksender.Wrong }, 400},
		{"no event", func(d *webhooksender.Delivery) { d.Event = "" }, 400},
		{"two ids", func(d *webhooksender.Delivery) { d.Header = header(headerDelivery, "a", "b") }, 400},
		{"two signatures", func(d *webhooksender.Delivery) {
			s := webhooksender.Sign("k1", d.Body)
			d.Header = header(headerSignature, s, s)
		}, 400},
		{"no signature", func(d *webhooksender.Delivery) { d.Signature = webhooksender.Missing }, 401},
		{"wrong signature", func(d *webhooksender.Delivery) { d.Signature = webhooksender.Wrong }, 401},
		{"correct", func(*webhooksender.Delivery) {}, 202},
	} {
		run.got = nil
		d := base
		c.change(&d)
		if res := post(d); res.Status != c.want {
			t.Errorf("%s: %d, want %d", c.name, res.Status, c.want)
		}
		if (len(run.got) == 1) != (c.want == 202) {
			t.Errorf("%s: %d deliveries dispatched", c.name, len(run.got))
		}
	}
	for err, want := range map[error]int{webhook.ErrDelivery: 400, webhook.ErrRate: 429, webhook.ErrClosed: 503, errors.New("disk"): 503} {
		run.err = err
		if res := post(base); res.Status != want {
			t.Errorf("%v: %d, want %d", err, res.Status, want)
		}
	}
	run.err = nil
	// The secret is read again for every request.
	for value, want := range map[string]int{"k2": 401, "k1": 202, "": 503, "none": 503} {
		stored = value
		if res := post(base); res.Status != want {
			t.Errorf("stored secret %q: %d, want %d", value, res.Status, want)
		}
	}
}

func TestConfigValidate(t *testing.T) {
	good := Config{Source: "s", Path: "/hook", Secret: secret.MustParse("secret://s/hook")}
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	for want, change := range map[string]func(*Config){
		"source":       func(c *Config) { c.Source = "a/b" },
		"path":         func(c *Config) { c.Path = "/" },
		"secret":       func(c *Config) { c.Secret = secret.Ref{} },
		"maxBodyBytes": func(c *Config) { c.MaxBodyBytes = -1 },
	} {
		c := good
		change(&c)
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
	for _, path := range []string{"hook", "/a/../b", "/hook/"} {
		c := good
		c.Path = path
		if c.Validate() == nil {
			t.Errorf("path %q was accepted", path)
		}
	}
}
