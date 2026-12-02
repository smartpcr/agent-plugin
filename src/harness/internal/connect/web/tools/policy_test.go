package webtools_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web/httpfetch"
	webtools "github.com/smartpcr/agent-plugin/src/harness/internal/connect/web/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/permit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
)

// approver answers every approval with outcome and counts the asks; it offers
// the session answer, which a subject-less Ask cannot turn into a grant.
type approver struct {
	human.Registry
	outcome human.Outcome
	asks    atomic.Int32
}

func (a *approver) Ask(context.Context, human.Item) (human.Answer, human.Actor, error) {
	a.asks.Add(1)
	return human.Answer{Outcome: a.outcome}, human.Actor{Channel: "tui", Name: "ana"}, nil
}

// fetchRig is web_fetch through the pipeline over the real http provider with
// the strict guard (no provider-wide loopback allowance), against a page on a
// loopback httptest server.
type fetchRig struct {
	url  string
	hits atomic.Int32
	reg  *approver
}

func newFetchRig(t *testing.T, outcome human.Outcome, network func(context.Context, session.ID) (bool, error)) (*fetchRig, func(t *testing.T) (code, text string, isErr bool)) {
	t.Helper()
	r := &fetchRig{reg: &approver{outcome: outcome}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		r.hits.Add(1)
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("local page"))
	}))
	t.Cleanup(srv.Close)
	r.url = srv.URL + "/page"
	rec := egresstest.New(t, srv.URL)
	p, err := httpfetch.New(httpfetch.Config{}, httpfetch.Options{
		Egress: rec.Service(), Resolver: rec.Resolver(),
		Permits: func(_ context.Context, origin string) (egress.Permit, func(), error) {
			return permit.New(t, httpfetch.PermitKind, origin), func() {}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	reg := web.New(web.Config{})
	if _, err := reg.RegisterFetch(p); err != nil {
		t.Fatal(err)
	}
	set := webtools.NewWith(reg, webtools.Options{Network: network, Resolver: rec.Resolver()})
	ts := pipelineWith(t, set, core.Config{Approval: approval.New(approval.Config{Registry: r.reg})})
	return r, func(t *testing.T) (string, string, bool) {
		t.Helper()
		offered, res := step(t, ts, "", webtools.FetchName, `{"url":"`+r.url+`"}`)
		if !offered {
			t.Fatal("web_fetch was not offered")
		}
		return string(res.Code), res.Text, res.IsError
	}
}

// Fetch safety step 3 (DH-ADR-33): a loopback destination is asked about on
// every call, even after it was approved once, and only the approved call
// reaches it; the provider itself admits no loopback address, so the approval
// is what opens the connection.
func TestWebFetchPrivateAsksEveryCall(t *testing.T) {
	r, fetch := newFetchRig(t, human.OutcomeAllowedSession, nil)
	for i := 1; i <= 2; i++ {
		code, text, isErr := fetch(t)
		if isErr || !strings.Contains(text, "local page") {
			t.Fatalf("call %d: error %v (%s) %q; want the page", i, isErr, code, text)
		}
		if got := r.reg.asks.Load(); got != int32(i) {
			t.Fatalf("after call %d the person was asked %d times; want once per call", i, got)
		}
	}
	if got := r.hits.Load(); got != 2 {
		t.Fatalf("the server saw %d requests; want 2", got)
	}
}

// A refused Ask sends nothing.
func TestWebFetchPrivateRefusedSendsNothing(t *testing.T) {
	r, fetch := newFetchRig(t, human.OutcomeDenied, nil)
	if _, _, isErr := fetch(t); !isErr {
		t.Fatal("a refused fetch succeeded")
	}
	if r.reg.asks.Load() != 1 || r.hits.Load() != 0 {
		t.Fatalf("asks %d, hits %d; want 1 ask and no request", r.reg.asks.Load(), r.hits.Load())
	}
}

// Fetch safety step 2: a session whose sandbox denies the network is refused
// web/network-denied before anyone is asked or anything is sent.
func TestWebFetchNetworkDenied(t *testing.T) {
	var asked session.ID
	r, fetch := newFetchRig(t, human.OutcomeAllowedOnce, func(_ context.Context, s session.ID) (bool, error) {
		asked = s
		return false, nil
	})
	code, text, isErr := fetch(t)
	if !isErr || !strings.Contains(code+text, webtools.ReasonNetworkDenied) {
		t.Fatalf("got error %v code %q text %q; want %s", isErr, code, text, webtools.ReasonNetworkDenied)
	}
	if asked != who.Session || r.reg.asks.Load() != 0 || r.hits.Load() != 0 {
		t.Fatalf("network asked for %q, asks %d, hits %d; want the caller's session, no ask, no request", asked, r.reg.asks.Load(), r.hits.Load())
	}
}

// recordingFetch is a fetch provider that answers without a network.
type recordingFetch struct{ urls []string }

func (f *recordingFetch) Info() web.ProviderInfo { return web.ProviderInfo{ID: "fake"} }
func (f *recordingFetch) Check(context.Context, string) web.Availability {
	return web.Availability{Usable: true, Provider: "fake"}
}
func (f *recordingFetch) Fetch(_ context.Context, r web.FetchRequest) (web.FetchResult, error) {
	f.urls = append(f.urls, r.URL)
	if len(r.Approved) != 0 {
		return web.FetchResult{}, http.ErrNotSupported
	}
	return web.FetchResult{Provider: "fake", URL: r.URL, Body: web.Body{Kind: web.BodyText, Text: "public page"}}, nil
}

// A public destination is allowed without an Ask and carries no approved
// address; a metadata address is refused web/forbidden-address before the body.
func TestWebFetchPublicAllowedMetadataRefused(t *testing.T) {
	rec := egresstest.New(t)
	rec.Host("public.test", "93.184.216.34")
	rec.Host("meta.test", "169.254.169.254")
	f := &recordingFetch{}
	reg := web.New(web.Config{})
	if _, err := reg.RegisterFetch(f); err != nil {
		t.Fatal(err)
	}
	a := &approver{outcome: human.OutcomeAllowedOnce}
	ts := pipelineWith(t, webtools.NewWith(reg, webtools.Options{Resolver: rec.Resolver()}),
		core.Config{Approval: approval.New(approval.Config{Registry: a})})
	if _, res := step(t, ts, "", webtools.FetchName, `{"url":"https://public.test/a"}`); res.IsError || !strings.Contains(res.Text, "public page") {
		t.Fatalf("public fetch: %+v", res)
	}
	_, res := step(t, ts, "", webtools.FetchName, `{"url":"http://meta.test/latest"}`)
	if !res.IsError || !strings.Contains(string(res.Code)+res.Text, "web/forbidden-address") {
		t.Fatalf("metadata fetch: %+v; want web/forbidden-address", res)
	}
	if a.asks.Load() != 0 || len(f.urls) != 1 {
		t.Fatalf("asks %d, provider calls %q; want no ask and only the public call", a.asks.Load(), f.urls)
	}
}

// approvedSeen is a fetch provider that records the approved addresses each
// fetch carries and answers without a network.
type approvedSeen struct{ approved [][]netip.Addr }

func (f *approvedSeen) Info() web.ProviderInfo { return web.ProviderInfo{ID: "seen"} }
func (f *approvedSeen) Check(context.Context, string) web.Availability {
	return web.Availability{Usable: true, Provider: "seen"}
}
func (f *approvedSeen) Fetch(_ context.Context, r web.FetchRequest) (web.FetchResult, error) {
	f.approved = append(f.approved, slices.Clone(r.Approved))
	return web.FetchResult{Provider: "seen", URL: r.URL, Body: web.Body{Kind: web.BodyText, Text: "page"}}, nil
}

// A refused Ask leaves nothing usable behind: when the same agent reruns the
// same call id and URL in a later batch, and the name now resolves public (so
// the policy allows it without an Ask), the body carries no approved address,
// so the refused private address can never be reached through it.
func TestWebFetchRefusedCandidateNeverApproves(t *testing.T) {
	rec := egresstest.New(t)
	rec.Host("flip.test", "10.0.0.7")
	f := &approvedSeen{}
	reg := web.New(web.Config{})
	if _, err := reg.RegisterFetch(f); err != nil {
		t.Fatal(err)
	}
	a := &approver{outcome: human.OutcomeDenied}
	ts := pipelineWith(t, webtools.NewWith(reg, webtools.Options{Resolver: rec.Resolver()}),
		core.Config{Approval: approval.New(approval.Config{Registry: a})})
	const args = `{"url":"http://flip.test/page"}`
	if _, res := step(t, ts, "", webtools.FetchName, args); !res.IsError || a.asks.Load() != 1 {
		t.Fatalf("private call: %+v, asks %d; want one refused Ask", res, a.asks.Load())
	}
	rec.Host("flip.test", "93.184.216.34")
	if _, res := step(t, ts, "", webtools.FetchName, args); res.IsError {
		t.Fatalf("rerun with a public answer: %+v", res)
	}
	if a.asks.Load() != 1 || len(f.approved) != 1 || len(f.approved[0]) != 0 {
		t.Fatalf("asks %d, approved per fetch %v; want one body run carrying no approved address", a.asks.Load(), f.approved)
	}
}

// fetchApproval: always asks before every fetch: an approved public fetch is
// sent, a refused one sends nothing, a private destination still carries its
// approved address, and metadata is refused before anyone is asked.
func TestWebFetchApprovalAlways(t *testing.T) {
	rec := egresstest.New(t)
	rec.Host("public.test", "93.184.216.34")
	rec.Host("private.test", "10.0.0.7")
	rec.Host("meta.test", "169.254.169.254")
	f := &approvedSeen{}
	reg := web.New(web.Config{})
	if _, err := reg.RegisterFetch(f); err != nil {
		t.Fatal(err)
	}
	a := &approver{outcome: human.OutcomeDenied}
	ts := pipelineWith(t, webtools.NewWith(reg, webtools.Options{Resolver: rec.Resolver(), FetchApproval: webtools.ApprovalAlways}),
		core.Config{Approval: approval.New(approval.Config{Registry: a})})

	if _, res := step(t, ts, "", webtools.FetchName, `{"url":"https://public.test/a"}`); !res.IsError || a.asks.Load() != 1 || len(f.approved) != 0 {
		t.Fatalf("refused public fetch: %+v, asks %d, sent %d; want one Ask and nothing sent", res, a.asks.Load(), len(f.approved))
	}
	a.outcome = human.OutcomeAllowedOnce
	if _, res := step(t, ts, "", webtools.FetchName, `{"url":"https://public.test/a"}`); res.IsError || a.asks.Load() != 2 || len(f.approved) != 1 || len(f.approved[0]) != 0 {
		t.Fatalf("approved public fetch: %+v, asks %d, approved %v; want a second Ask and one send with no approved address", res, a.asks.Load(), f.approved)
	}
	if _, res := step(t, ts, "", webtools.FetchName, `{"url":"http://private.test/a"}`); res.IsError || a.asks.Load() != 3 ||
		len(f.approved) != 2 || !slices.Equal(f.approved[1], []netip.Addr{netip.MustParseAddr("10.0.0.7")}) {
		t.Fatalf("approved private fetch: %+v, asks %d, approved %v; want an Ask and 10.0.0.7 approved", res, a.asks.Load(), f.approved)
	}
	_, res := step(t, ts, "", webtools.FetchName, `{"url":"http://meta.test/latest"}`)
	if !res.IsError || !strings.Contains(string(res.Code)+res.Text, "web/forbidden-address") || a.asks.Load() != 3 || len(f.approved) != 2 {
		t.Fatalf("metadata: %+v, asks %d; want web/forbidden-address with no Ask and nothing sent", res, a.asks.Load())
	}
}

// tool.web's configuration offers private and always, and refuses never.
func TestConfigFetchApproval(t *testing.T) {
	for v, ok := range map[string]bool{"": true, "private": true, "always": true, "never": false, "Always": false} {
		if err := (webtools.Config{FetchApproval: v}).Validate(); (err == nil) != ok {
			t.Errorf("fetchApproval %q: err %v, want ok %v", v, err, ok)
		}
	}
}
