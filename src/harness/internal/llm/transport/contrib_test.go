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
	field    string
	dest     string
	permit   context.Context
	err      error
	settled  []bool
	released int
}

func (x *contributor) Prepare(_ context.Context, _ []byte, m Meta) (Contribution, error) {
	if x.err != nil {
		return Contribution{}, x.err
	}
	if x.field == "" {
		return Contribution{}, nil
	}
	dest := x.dest
	if dest == "" {
		dest = m.URL
	}
	return Contribution{Field: json.RawMessage(x.field), Destination: dest, Permit: x.permit,
		Release: func() { x.released++ },
		Settle: func(ok bool) error {
			x.settled = append(x.settled, ok)
			if !ok {
				return errors.New("settle refused")
			}
			return nil
		}}, nil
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
	p, err := c.Prepare(context.Background(), []byte(`{"model":"m"}`+"\n"), Meta{Session: "s", URL: "https://api.example.com/v1/messages"})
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
	if bogus.released != 1 || a.released != 0 {
		t.Errorf("released bogus=%d a=%d, want the omitted field released at once", bogus.released, a.released)
	}
	p.Release()
	p.Release()
	if a.released != 1 || b.released != 1 {
		t.Errorf("released a=%d b=%d, want once each", a.released, b.released)
	}
}

// A field whose destination does not name the request's origin is omitted,
// released and logged; an empty URL reaches nothing.
func TestContributionsKeepToTheirDestination(t *testing.T) {
	here, there := &contributor{field: `1`, dest: "https://api.example.com"}, &contributor{field: `2`, dest: "https://logs.example.net"}
	c, warns := registry(t, map[string]*contributor{"here": here, "there": there})
	p, err := c.Prepare(context.Background(), []byte(`{}`), Meta{URL: "https://api.example.com/v1/messages"})
	if err != nil || string(p.Body) != `{"here":1}` {
		t.Fatalf("body = %s, %v; want only the field for api.example.com", p.Body, err)
	}
	if there.released != 1 || !strings.Contains(strings.Join(*warns, "\n"), `"there" omitted: its destination`) {
		t.Errorf("the misdirected field: released %d, warnings %q", there.released, *warns)
	}
	if p, _ := c.Prepare(context.Background(), []byte(`{}`), Meta{}); p.Contributed() {
		t.Errorf("a request with no URL carried %v", p.Names)
	}
}

// Bind ends with a permit's cause when consent is withdrawn before the
// response; sent then reports it. After sent, a withdrawal no longer cuts it.
func TestPreparedBindFollowsConsent(t *testing.T) {
	permit, withdraw := context.WithCancelCause(context.Background())
	x := &contributor{field: `1`, permit: permit}
	c, _ := registry(t, map[string]*contributor{"x": x})
	p := must(c.Prepare(context.Background(), []byte(`{}`), Meta{URL: "http://h"}))
	kept := must(c.Prepare(context.Background(), []byte(`{}`), Meta{URL: "http://h"}))
	if p.Withdrawn() {
		t.Fatal("withdrawn before any withdrawal")
	}
	bctx, sent, done := kept.Bind(context.Background())
	if !sent() {
		t.Fatal("consent held, but sent reports it withdrawn")
	}
	bctx2, sent2, done2 := p.Bind(context.Background())
	defer done2()
	withdraw(errors.New("withdrawn"))
	<-bctx2.Done()
	if !p.Withdrawn() || sent2() || context.Cause(bctx2).Error() != "withdrawn" {
		t.Errorf("withdrawal: Withdrawn %t, cause %v", p.Withdrawn(), context.Cause(bctx2))
	}
	if bctx.Err() != nil {
		t.Error("a withdrawal after sent cut the request")
	}
	done()
	if bctx.Err() == nil {
		t.Error("done left the bound context open")
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func TestContributionsEdges(t *testing.T) {
	ctx := context.Background()
	var nilc *Contributions
	if p, err := nilc.Prepare(ctx, []byte(`{"a":1}`), Meta{}); err != nil || p.Contributed() || string(p.Body) != `{"a":1}` {
		t.Errorf("nil registry: %s %v", p.Body, err)
	}
	c, _ := registry(t, map[string]*contributor{"log": {field: `1`}})
	if p, err := c.Prepare(ctx, []byte(`{}`), Meta{URL: "http://h"}); err != nil || string(p.Body) != `{"log":1}` {
		t.Errorf("empty base: %s %v", p.Body, err)
	}
	var f *vocab.Failure
	if _, err := c.Prepare(ctx, []byte(`{"log":0}`), Meta{URL: "http://h"}); !errors.As(err, &f) || f.Code != vocab.CodeRequestExtension {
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
