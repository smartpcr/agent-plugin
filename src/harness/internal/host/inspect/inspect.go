// Package inspect is host.inspect (C195, DH-D-EXT-8; docs/harness/areas/
// extensions.md §6.1, DH-ADR-EXT-9): a read-only view of the composed harness.
// It holds a registry of providers (registration is an effect); each provider
// names its methods, and a query of one returns JSON built from live registries or
// from schemas derived from Go types. No provider method changes anything: the
// Inspector the tool and the owner's route read has no mutating method, and a
// method is a read of its Sources only.
package inspect

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Name is the component's catalogue name.
const Name = "host.inspect"

// Key is the provider registry host.inspect provides.
var Key = cordis.NewServiceKey[*Registry]("host.inspect")

// The reasons of a refused query: an unknown provider, method or target are
// distinct, so the model can tell which step of its query to fix.
const (
	ReasonUnknownProvider herr.Reason = "inspect/unknown-provider"
	ReasonUnknownMethod   herr.Reason = "inspect/unknown-method"
	ReasonUnknownTarget   herr.Reason = "inspect/unknown-target"
	ReasonInvalidInput    herr.Reason = "inspect/invalid-input"
	ReasonUnavailable     herr.Reason = "inspect/unavailable"
)

// Request is one query: a provider, one of its methods and the method's input.
// Visible is the asking agent's tools, nil for the owner, who sees the registry's
// whole catalogue.
type Request struct {
	Provider string
	Method   string
	Input    json.RawMessage
	Visible  []*tools.Declaration
}

// Method is one read of a provider. Input describes its input's shape, "" for
// none; Read answers a Request with a value encoded as JSON.
type Method struct {
	Name        string
	Description string
	Input       string
	Read        func(Request) (any, error)
}

// Provider is a named set of read methods.
type Provider struct {
	Name        string
	Description string
	Methods     []Method
}

// MethodInfo is one method of a directory row.
type MethodInfo struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Input       string `json:"input,omitempty"`
}

// ProviderInfo is one provider of the directory with its methods.
type ProviderInfo struct {
	Name        string       `json:"name"`
	Description string       `json:"description"`
	Methods     []MethodInfo `json:"methods"`
}

// Inspector is the read-only view: the provider directory and one query. It has
// no method that changes anything.
type Inspector interface {
	// Directory is every provider with its methods, sorted by name.
	Directory() []ProviderInfo
	// Query answers r as JSON.
	Query(r Request) (json.RawMessage, error)
}

// Registry holds the providers; Register is the one way in, as an effect of the
// registering fiber.
type Registry struct {
	mu        sync.Mutex
	providers []*Provider
}

// NewRegistry is an empty registry.
func NewRegistry() *Registry { return &Registry{} }

var _ Inspector = (*Registry)(nil)

// Register files p for as long as ctx's fiber holds the effect. A provider with no
// name or method, or whose name is already registered, is refused.
func (r *Registry) Register(ctx *cordis.Context, p Provider) (*cordis.EffectHandle, error) {
	return ctx.Effect("inspect provider "+p.Name, func() (cordis.Disposer, error) {
		remove, err := r.add(p)
		if err != nil {
			return nil, err
		}
		return func() error { remove(); return nil }, nil
	})
}

func (r *Registry) add(p Provider) (func(), error) {
	if p.Name == "" || len(p.Methods) == 0 {
		return nil, errors.New("inspect: a provider needs a name and a method")
	}
	for _, m := range p.Methods {
		if m.Name == "" || m.Read == nil {
			return nil, errors.New("inspect: provider " + p.Name + " has a method with no name or read")
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if slices.ContainsFunc(r.providers, func(q *Provider) bool { return q.Name == p.Name }) {
		return nil, errors.New("inspect: provider " + p.Name + " is already registered")
	}
	own := &p
	r.providers = append(r.providers, own)
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.providers = slices.DeleteFunc(r.providers, func(q *Provider) bool { return q == own })
	}, nil
}

// Directory is every registered provider with its methods, sorted by name.
func (r *Registry) Directory() []ProviderInfo {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]ProviderInfo, 0, len(r.providers))
	for _, p := range r.providers {
		info := ProviderInfo{Name: p.Name, Description: p.Description, Methods: make([]MethodInfo, 0, len(p.Methods))}
		for _, m := range p.Methods {
			info.Methods = append(info.Methods, MethodInfo{Name: m.Name, Description: m.Description, Input: m.Input})
		}
		out = append(out, info)
	}
	slices.SortFunc(out, func(a, b ProviderInfo) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// Query runs r's method and encodes its answer.
func (r *Registry) Query(rq Request) (json.RawMessage, error) {
	m, err := r.method(rq.Provider, rq.Method)
	if err != nil {
		return nil, err
	}
	v, err := m.Read(rq)
	if err != nil {
		return nil, err
	}
	return json.Marshal(v)
}

func (r *Registry) method(provider, method string) (Method, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	i := slices.IndexFunc(r.providers, func(p *Provider) bool { return p.Name == provider })
	if i < 0 {
		return Method{}, herr.Newf(ReasonUnknownProvider, "no provider %q; call with no argument for the directory", provider)
	}
	p := r.providers[i]
	j := slices.IndexFunc(p.Methods, func(m Method) bool { return m.Name == method })
	if j < 0 {
		return Method{}, herr.Newf(ReasonUnknownMethod, "provider %s has no method %q", provider, method)
	}
	return p.Methods[j], nil
}

// decode reads in into v strictly; an empty input leaves v as it is.
func decode(in json.RawMessage, v any) error {
	in = bytes.TrimSpace(in)
	if len(in) == 0 || string(in) == "null" {
		return nil
	}
	d := json.NewDecoder(bytes.NewReader(in))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return herr.Wrap(ReasonInvalidInput, err, "input")
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return herr.New(ReasonInvalidInput, "input holds more than one value")
	}
	return nil
}
