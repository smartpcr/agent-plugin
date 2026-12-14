package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptrace"
	"net/url"
	"slices"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
)

// ContributionsKey is the request-contribution registry (llm.md sec. 6.1,
// replaces UP-SVC-deepseekLlmApiExtensions); llm.runtime provides it.
var ContributionsKey = cordis.NewServiceKey[*Contributions]("llm.contributions")

// Meta is what a contributor learns about the request it prepares for.
// Session is "" when the request is not attributed to a session; URL is the
// endpoint the request is sent to.
type Meta struct {
	Session string
	Route   vocab.RouteID
	Model   string
	URL     string
}

// Reaches reports whether destination, a sharing permit's, names the origin of
// the request's URL (egress.Allows). An empty or unparsable URL reaches nothing.
func (m Meta) Reaches(destination string) bool {
	u, err := url.Parse(m.URL)
	return err == nil && egress.Allows(destination, u)
}

// Settle tells a contributor whether the request that carried its field was
// accepted (HTTP 2xx) or rejected as invalid; it runs at most once.
type Settle func(accepted bool) error

// Contribution is one prepared field and the consent it is sent under. A nil
// Field contributes nothing.
type Contribution struct {
	Field  json.RawMessage
	Settle Settle
	// Destination is the endpoint the field may be sent to (its permit's): a
	// request whose URL it does not name (Meta.Reaches) carries no field.
	Destination string
	// Permit ends when consent to send the field is withdrawn; nil never ends.
	// A field whose permit ends before its request is sent is not sent.
	Permit context.Context
	// Release gives the consent back. It runs once, on every exit, when the
	// request no longer needs the field, whether or not the field was sent.
	Release func()
}

// Contributor prepares one named top-level field of a request body. An error
// omits the field and is logged; the contributor then holds nothing.
type Contributor interface {
	Prepare(ctx context.Context, body []byte, meta Meta) (Contribution, error)
}

// Contributions is the registry of named contributors. The zero value and a
// nil *Contributions contribute nothing. It is safe for concurrent use.
type Contributions struct {
	warn func(format string, args ...any)

	mu sync.Mutex
	m  map[string]Contributor
}

// NewContributions is an empty registry whose failures go to warn; nil drops
// them.
func NewContributions(warn func(format string, args ...any)) *Contributions {
	return &Contributions{warn: warn}
}

// Register adds x under name, the top-level field it fills, until release.
func (c *Contributions) Register(name string, x Contributor) (release func(), err error) {
	if name == "" || x == nil {
		return nil, errors.New("transport: a contribution needs a name and a contributor")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, dup := c.m[name]; dup {
		return nil, fmt.Errorf("transport: contribution %q is already registered", name)
	}
	if c.m == nil {
		c.m = map[string]Contributor{}
	}
	c.m[name] = x
	var once sync.Once
	return func() {
		once.Do(func() {
			c.mu.Lock()
			delete(c.m, name)
			c.mu.Unlock()
		})
	}, nil
}

// Prepared is a request body with its contributions merged, their
// settlement and their consent. The caller releases it on every exit.
type Prepared struct {
	Body     []byte
	Names    []string
	settles  []Settle
	permits  []context.Context
	releases []func()
	warn     func(format string, args ...any)
	once     sync.Once
	released sync.Once
}

// Contributed reports whether any field was added.
func (p *Prepared) Contributed() bool { return len(p.Names) > 0 }

// Settle tells every contributor whose field was sent the outcome, once. A
// contributor's failure is logged and never fails the model request.
func (p *Prepared) Settle(accepted bool) {
	p.once.Do(func() {
		for i, s := range p.settles {
			if s == nil {
				continue
			}
			if err := s(accepted); err != nil {
				p.logf("transport: contribution %q: settle(%t): %v", p.Names[i], accepted, err)
			}
		}
	})
}

// Withdrawn reports whether consent to a contributed field has ended.
func (p *Prepared) Withdrawn() bool {
	for _, c := range p.permits {
		if c != nil && c.Err() != nil {
			return true
		}
	}
	return false
}

// Bind is ctx ended, with the permit's cause, as soon as consent to a
// contributed field is withdrawn before the response begins: the request
// carrying the fields is sent under it. The watch stops at the response's
// first byte (an HTTP client trace on the bound context), so a withdrawal
// after that never cuts the response; sent stops it too, for a transport that
// does not trace, and reports whether the request was cut. done ends the
// bound context.
func (p *Prepared) Bind(ctx context.Context) (bound context.Context, sent func() bool, done func()) {
	bctx, cancel := context.WithCancelCause(ctx)
	var mu sync.Mutex
	in, cut := false, false
	answered := func() {
		mu.Lock()
		in = true
		mu.Unlock()
	}
	var stops []func() bool
	for _, c := range p.permits {
		if c == nil {
			continue
		}
		c := c
		stops = append(stops, context.AfterFunc(c, func() {
			mu.Lock()
			defer mu.Unlock()
			if !in {
				cut = true
				cancel(context.Cause(c))
			}
		}))
	}
	bctx = httptrace.WithClientTrace(bctx, &httptrace.ClientTrace{GotFirstResponseByte: answered})
	return bctx, func() bool {
		answered()
		for _, stop := range stops {
			stop()
		}
		mu.Lock()
		defer mu.Unlock()
		return !cut
	}, func() { cancel(nil) }
}

// Release gives back every contribution's consent, once. A nil Prepared
// holds nothing.
func (p *Prepared) Release() {
	if p == nil {
		return
	}
	p.released.Do(func() { releaseAll(p.releases) })
}

func releaseAll(rs []func()) {
	for _, r := range rs {
		if r != nil {
			r()
		}
	}
}

func (x Contribution) release() {
	if x.Release != nil {
		x.Release()
	}
}

func (p *Prepared) logf(format string, args ...any) {
	if p.warn != nil {
		p.warn(format, args...)
	}
}

// Prepare runs every contributor on body, a JSON object, after serialisation
// and appends their fields after the base fields in name order, so the bytes
// are reproducible. A failing contributor, and a field whose destination does
// not name meta.URL, are omitted and logged; a field that names a base field
// fails the call with llm/request-extension; a cancelled ctx returns ctx's
// error. Every omitted field is released at once, and every field on a failed
// call.
func (c *Contributions) Prepare(ctx context.Context, body []byte, meta Meta) (*Prepared, error) {
	p := &Prepared{Body: body}
	if c == nil {
		return p, nil
	}
	p.warn = c.warn
	c.mu.Lock()
	names := make([]string, 0, len(c.m))
	for n := range c.m {
		names = append(names, n)
	}
	xs := make(map[string]Contributor, len(c.m))
	for n, x := range c.m {
		xs[n] = x
	}
	c.mu.Unlock()
	if len(names) == 0 {
		return p, nil
	}
	slices.Sort(names)
	var base map[string]json.RawMessage
	if err := json.Unmarshal(body, &base); err != nil {
		return nil, fail(vocab.CodeRequestExtension, "the request body is not a JSON object: %v", err)
	}
	var fields bytes.Buffer
	for _, n := range names {
		x, err := xs[n].Prepare(ctx, body, meta)
		if ctx.Err() != nil {
			if err == nil {
				x.release()
			}
			// Nothing was sent: no contributor is settled.
			p.Release()
			return nil, context.Cause(ctx)
		}
		if err != nil {
			p.logf("transport: contribution %q omitted: %v", n, err)
			continue
		}
		omit := ""
		switch {
		case x.Field == nil:
		case !json.Valid(x.Field):
			omit = "its field is not JSON"
		case !meta.Reaches(x.Destination):
			omit = fmt.Sprintf("its destination %q does not name the request's origin", x.Destination)
		}
		if x.Field == nil || omit != "" {
			x.release()
			if omit != "" {
				p.logf("transport: contribution %q omitted: %s", n, omit)
			}
			continue
		}
		if _, clash := base[n]; clash {
			x.release()
			p.Release()
			return nil, fail(vocab.CodeRequestExtension, "contribution %q names a base field of the request", n)
		}
		key, _ := json.Marshal(n)
		fields.WriteByte(',')
		fields.Write(key)
		fields.WriteByte(':')
		fields.Write(x.Field)
		p.Names = append(p.Names, n)
		p.settles = append(p.settles, x.Settle)
		p.permits = append(p.permits, x.Permit)
		p.releases = append(p.releases, x.Release)
	}
	if !p.Contributed() {
		return p, nil
	}
	trimmed := bytes.TrimRight(body, " \t\r\n")
	merged := make([]byte, 0, len(trimmed)+fields.Len())
	merged = append(merged, trimmed[:len(trimmed)-1]...)
	extra := fields.Bytes()
	if len(base) == 0 {
		extra = extra[1:]
	}
	merged = append(merged, extra...)
	p.Body = append(merged, '}')
	return p, nil
}

// Replaceable reports whether a provider's refusal of a request that carried
// contributions earns one replacement request without them: the request was
// invalid or too large.
func Replaceable(err error) bool {
	var f *vocab.Failure
	if !errors.As(err, &f) {
		return false
	}
	return f.Code == vocab.CodeInvalidRequest || f.Status == 413
}
