package transport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
)

type contributor struct {
	field   string
	err     error
	settled []bool
}

func (x *contributor) Prepare(context.Context, []byte, Meta) (json.RawMessage, Settle, error) {
	if x.err != nil {
		return nil, nil, x.err
	}
	if x.field == "" {
		return nil, nil, nil
	}
	return json.RawMessage(x.field), func(ok bool) error {
		x.settled = append(x.settled, ok)
		if !ok {
			return errors.New("settle refused")
		}
		return nil
	}, nil
}

func registry(t *testing.T, xs map[string]*contributor) (*Contributions, *[]string) {
	t.Helper()
	var warns []string
	c := NewContributions(func(f string, a ...any) { warns = append(warns, fmt.Sprintf(f, a...)) })
	for n, x := range xs {
		if _, err := c.Register(n, x); err != nil {
			t.Fatal(err)
		}
	}
	return c, &warns
}

// Fields follow the base fields in name order; a failing or invalid
// contributor is omitted and logged; settle runs once per sent field.
func TestContributionsMergeInNameOrder(t *testing.T) {
	b, a := &contributor{field: `{"x":1}`}, &contributor{field: `[2]`}
	bad, bogus, none := &contributor{err: errors.New("boom")}, &contributor{field: `{`}, &contributor{}
	c, warns := registry(t, map[string]*contributor{"b": b, "a": a, "bad": bad, "bogus": bogus, "none": none})
	p, err := c.Prepare(context.Background(), []byte(`{"model":"m"}`+"\n"), Meta{Session: "s"})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(p.Body), `{"model":"m","a":[2],"b":{"x":1}}`; got != want {
		t.Fatalf("body = %s, want %s", got, want)
	}
	if !p.Contributed() || strings.Join(p.Names, ",") != "a,b" {
		t.Errorf("names = %v", p.Names)
	}
	if w := strings.Join(*warns, "\n"); !strings.Contains(w, `"bad" omitted: boom`) || !strings.Contains(w, `"bogus" omitted`) {
		t.Errorf("warnings = %q", *warns)
	}
	p.Settle(false)
	p.Settle(true)
	if len(a.settled) != 1 || a.settled[0] || len(b.settled) != 1 {
		t.Errorf("settled a=%v b=%v, want one false each", a.settled, b.settled)
	}
	if !strings.Contains(strings.Join(*warns, "\n"), "settle(false): settle refused") {
		t.Errorf("a failing settle was not logged: %q", *warns)
	}
}

func TestContributionsEdges(t *testing.T) {
	ctx := context.Background()
	var nilc *Contributions
	if p, err := nilc.Prepare(ctx, []byte(`{"a":1}`), Meta{}); err != nil || p.Contributed() || string(p.Body) != `{"a":1}` {
		t.Errorf("nil registry: %s %v", p.Body, err)
	}
	c, _ := registry(t, map[string]*contributor{"log": {field: `1`}})
	if p, err := c.Prepare(ctx, []byte(`{}`), Meta{}); err != nil || string(p.Body) != `{"log":1}` {
		t.Errorf("empty base: %s %v", p.Body, err)
	}
	var f *vocab.Failure
	if _, err := c.Prepare(ctx, []byte(`{"log":0}`), Meta{}); !errors.As(err, &f) || f.Code != vocab.CodeRequestExtension {
		t.Errorf("a clash with a base field = %v, want %s", err, vocab.CodeRequestExtension)
	}
	if _, err := c.Register("log", &contributor{}); err == nil {
		t.Error("a duplicate name registered")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := c.Prepare(cancelled, []byte(`{}`), Meta{}); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled = %v", err)
	}
	if !Replaceable(&vocab.Failure{Code: vocab.CodeInvalidRequest}) || !Replaceable(&vocab.Failure{Status: 413}) ||
		Replaceable(&vocab.Failure{Status: 500}) || Replaceable(errors.New("x")) {
		t.Error("Replaceable misclassifies")
	}
}
