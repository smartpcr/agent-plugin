package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
)

// ContributionsKey is the request-contribution registry (llm.md sec. 6.1,
// replaces UP-SVC-deepseekLlmApiExtensions); llm.runtime provides it.
var ContributionsKey = cordis.NewServiceKey[*Contributions]("llm.contributions")

// Meta is what a contributor learns about the request it prepares for.
// Session is "" when the request is not attributed to a session.
type Meta struct {
	Session string
	Route   vocab.RouteID
	Model   string
}

// Settle tells a contributor whether the request that carried its field was
// accepted (HTTP 2xx) or rejected as invalid; it runs at most once.
type Settle func(accepted bool) error

// Contributor prepares one named top-level field of a request body. A nil
// field contributes nothing; an error omits the field and is logged.
type Contributor interface {
	Prepare(ctx context.Context, body []byte, meta Meta) (json.RawMessage, Settle, error)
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

// Prepared is a request body with its contributions merged, and their
// settlement.
type Prepared struct {
	Body    []byte
	Names   []string
	settles []Settle
	warn    func(format string, args ...any)
	once    sync.Once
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

func (p *Prepared) logf(format string, args ...any) {
	if p.warn != nil {
		p.warn(format, args...)
	}
}

// Prepare runs every contributor on body, a JSON object, after serialisation
// and appends their fields after the base fields in name order, so the bytes
// are reproducible. A failing contributor is omitted and logged; a field that
// names a base field fails the call with llm/request-extension; a cancelled
// ctx returns ctx's error.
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
		field, settle, err := xs[n].Prepare(ctx, body, meta)
		if ctx.Err() != nil {
			// Nothing was sent: no contributor is settled.
			return nil, context.Cause(ctx)
		}
		if err != nil {
			p.logf("transport: contribution %q omitted: %v", n, err)
			continue
		}
		if field == nil {
			continue
		}
		if !json.Valid(field) {
			p.logf("transport: contribution %q omitted: its field is not JSON", n)
			continue
		}
		if _, clash := base[n]; clash {
			return nil, fail(vocab.CodeRequestExtension, "contribution %q names a base field of the request", n)
		}
		key, _ := json.Marshal(n)
		fields.WriteByte(',')
		fields.Write(key)
		fields.WriteByte(':')
		fields.Write(field)
		p.Names = append(p.Names, n)
		p.settles = append(p.settles, settle)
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
