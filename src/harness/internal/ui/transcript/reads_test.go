package transcript

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/mask"
)

// ownerPeer is a signed-in owner, the peer every request of these tests comes
// from.
type ownerPeer struct{}

func (ownerPeer) ID() string                  { return "p1" }
func (ownerPeer) Principal() access.Principal { return access.OwnerPrincipal() }
func (ownerPeer) Context() context.Context    { return bg }
func (ownerPeer) FormToken() string           { return "form-p1" }

// Rows is the projection's nodes that start before the cut, in seq order, and
// leaves out nodes an earlier, further fold added; Text and Ended read them.
func TestRowsStopAtTheCut(t *testing.T) {
	r := record(t)
	r.turns(t)
	s := r.svc(nil)
	all := ok(s.Rows(bg, "s1", 6))
	var kinds []string
	for _, row := range all {
		kinds = append(kinds, row.Kind)
	}
	if got := strings.Join(kinds, ","); got != "turn,user,assistant,turn,user" {
		t.Fatalf("rows %s, want turn,user,assistant,turn,user", got)
	}
	if !Ended(all[0]) || Ended(all[3]) || Ended(all[1]) {
		t.Errorf("Ended: turn 1 %v, turn 2 %v, user %v; want only turn 1 ended", Ended(all[0]), Ended(all[3]), Ended(all[1]))
	}
	if Text(all[0]) != "" || Text(all[4]) != "again" {
		t.Errorf("Text: turn %q, user %q; want none and again", Text(all[0]), Text(all[4]))
	}
	early := ok(s.Rows(bg, "s1", 3))
	if len(early) != 3 || early[2].Kind != KindAssistant {
		t.Errorf("rows before 3: %+v, want the first turn's three", early)
	}
}

// Without a session store every read is ErrUnavailable and draws nothing.
func TestReadsWithoutAStoreAreUnavailable(t *testing.T) {
	s := New(Options{Query: nil})
	if _, err := s.Rows(bg, "s1", 1); !errors.Is(err, ErrUnavailable) {
		t.Errorf("Rows: %v", err)
	}
	if _, err := s.Page(bg, ui.Req{}, "s1"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("Page: %v", err)
	}
	if _, err := s.History(bg, ui.Req{}, "s1", Window{}); !errors.Is(err, ErrUnavailable) {
		t.Errorf("History: %v", err)
	}
	if _, err := s.Body(bg, ui.Req{}, "s1", "turn:1", "", 0, 1); !errors.Is(err, ErrUnavailable) {
		t.Errorf("Body: %v", err)
	}
	if _, err := s.AssistantText(bg, "s1", 0); !errors.Is(err, ErrUnavailable) {
		t.Errorf("AssistantText: %v", err)
	}
}

// AssistantText of a seq past the log is no message.
func TestAssistantTextPastTheLog(t *testing.T) {
	r := record(t)
	r.turns(t)
	if _, err := r.svc(nil).AssistantText(bg, "s1", 40); err == nil || !strings.Contains(err.Error(), "no event at 40") {
		t.Errorf("AssistantText(40) = %v, want no event at 40", err)
	}
}

// A body's address carries its part and cut, and its line only past the
// first; the session and key are escaped.
func TestBodyRefURL(t *testing.T) {
	b := BodyRef{Session: "s 1", Key: "tool:a/b", At: 7}
	if got := b.URL("output", 0); got != "/sessions/s%201/nodes/tool:a%2Fb/body?at=7&part=output" {
		t.Errorf("URL from 0 = %s", got)
	}
	if got := b.URL("output", 20); got != "/sessions/s%201/nodes/tool:a%2Fb/body?at=7&from=20&part=output" {
		t.Errorf("URL from 20 = %s", got)
	}
}

// conversation.body answers a node's body as of its cut, 422 for a cut or
// line out of range, 404 for a part the node does not have and 500, with a
// warning, for a body that cannot be drawn.
func TestBodyRouteAnswers(t *testing.T) {
	probe := builtins(mask.Masker{})[0]
	probe.Kind = "probe"
	probe.Body = func(s State, q BodyQuery, env ui.Req) (ui.SafeHTML, error) {
		if q.Part == "broken" {
			return ui.SafeHTML{}, errors.New("the part cannot be drawn")
		}
		return turnView.HTML(env, decode[turnData](s))
	}
	r := record(t)
	r.append(t)(event.TurnStartType.Draft(event.TurnStart{Turn: 1}))
	s := r.svc(nil, probe)
	routes := web.New(web.Config{}, web.Options{Peer: func(*http.Request) (listen.Peer, bool) { return ownerPeer{}, true },
		Resolver: access.Stores{Sessions: r.q}})
	if _, err := routes.Handle(testkit.Tree(t), s.Routes()...); err != nil {
		t.Fatal(err)
	}
	get := func(key, query string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/sessions/s1/nodes/"+key+"/body?"+query, nil)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.Header.Set("HX-Request", "true")
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		return rec
	}
	if rec := get("probe:1", "part=&at=1"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `<div class="t-turn" data-turn="1"></div>`) {
		t.Errorf("the body: %d %s", rec.Code, rec.Body)
	}
	for _, c := range []struct {
		name, key, query string
		code             int
	}{
		{"no cut", "probe:1", "part=&at=0", http.StatusUnprocessableEntity},
		{"negative line", "probe:1", "part=&at=1&from=-1", http.StatusUnprocessableEntity},
		{"cut not a number", "probe:1", "part=&at=x", 0},
		{"no such node", "probe:9", "part=&at=1", http.StatusNotFound},
		{"broken part", "probe:1", "part=broken&at=1", http.StatusInternalServerError},
	} {
		rec := get(c.key, c.query)
		if c.code == 0 {
			if rec.Code < 400 || rec.Code >= 500 {
				t.Errorf("%s: %d %s, want a refusal", c.name, rec.Code, rec.Body)
			}
			continue
		}
		if rec.Code != c.code {
			t.Errorf("%s: %d %s, want %d", c.name, rec.Code, rec.Body, c.code)
		}
	}
	if warns := strings.Join(r.warns, "\n"); !strings.Contains(warns, `the body "broken" of probe:1 in s1`) {
		t.Errorf("no warning for the broken part in:\n%s", warns)
	}
}

// Register adds a kind as an effect of its owner, which unloading removes;
// an invalid definition is refused.
func TestRegisterIsAnEffectOfItsOwner(t *testing.T) {
	root := cordis.New(cordis.WithExporters())
	t.Cleanup(root.Dispose)
	s := New(Options{})
	d := echo()
	if err := s.Register(root, d); err != nil {
		t.Fatal(err)
	}
	if _, found := s.reg.def(d.Kind); !found {
		t.Fatalf("%s is not registered", d.Kind)
	}
	if err := s.Register(root, NodeDef{Kind: "half"}); !errors.Is(err, ErrInvalidDef) {
		t.Errorf("Register of a definition without types: %v", err)
	}
	root.Dispose()
	if _, found := s.reg.def(d.Kind); found {
		t.Errorf("%s outlives its owner", d.Kind)
	}
}

// History's windows: Around takes half before the seq and the rest after; a
// Before window at 0 is empty and still replaces the "load earlier" control,
// and one with older nodes left offers them.
func TestHistoryWindows(t *testing.T) {
	r := record(t)
	r.turns(t)
	s := r.svc(nil)
	around := ok(s.History(bg, ui.Req{}, "s1", Window{Mode: Around, Seq: 2, Limit: 4})).String()
	for _, want := range []string{`data-seq="0"`, `data-seq="1"`, `data-seq="2"`, `data-seq="4"`} {
		if !strings.Contains(around, want) {
			t.Errorf("the window around 2 lacks %s:\n%s", want, around)
		}
	}
	if strings.Contains(around, `data-seq="5"`) {
		t.Errorf("the window around 2 holds more than 4 nodes:\n%s", around)
	}
	none := ok(s.History(bg, ui.Req{}, "s1", Window{Mode: Before, Seq: 0})).String()
	if strings.Contains(none, "t-node") {
		t.Errorf("a Before window at 0 draws nodes:\n%s", none)
	}
	before := ok(s.History(bg, ui.Req{}, "s1", Window{Mode: Before, Seq: 5, Limit: 1})).String()
	if !strings.Contains(before, `data-seq="4"`) || strings.Contains(before, `data-seq="2"`) {
		t.Errorf("the window before 5 is not the turn at 4:\n%s", before)
	}
	if !strings.Contains(before, "s1") {
		t.Errorf("the window before 5 offers no earlier nodes:\n%s", before)
	}
}

// The tree's lookups with nothing provided: no store, no fetcher, and text
// as it is without a secret store.
func TestTreeWithoutServices(t *testing.T) {
	tr := &tree{ctx: testkit.Tree(t)}
	if q, found := tr.query(); found || q != nil {
		t.Errorf("query without a store: %v %v", q, found)
	}
	if f, found := tr.fetch(); found || f != nil {
		t.Errorf("fetch without egress: %v", found)
	}
	if got := tr.known("sk-123"); got != "sk-123" {
		t.Errorf("known without a secret store = %q", got)
	}
}

// A claiming definition takes the event alone, two claims are an error naming
// both, a match that panics is an error, a kind is defined once, and a fold that
// leaves no JSON fails its node.
func TestRegistryClaimsAndFailures(t *testing.T) {
	r := record(t)
	r.user(t, "u1", "hi")
	ev := event.Of(ok(r.q.Observe(bg, "s1", query.Window{From: 0, Limit: 1})).Events[0])
	def := func(kind string, claim, matches, boom bool) NodeDef {
		d := echo()
		d.Kind, d.Types = kind, []string{ev.Type()}
		d.Match = func(event.Event) (string, Role, bool, bool) {
			if boom {
				panic("bad match")
			}
			return "x", Start, claim, matches
		}
		return d
	}
	reg := newRegistry()
	for _, d := range []NodeDef{def("a", false, true, false), def("b", false, false, false)} {
		ok(reg.define(d))
	}
	if ms := ok(reg.matches(ev)); len(ms) != 1 || ms[0].key != "a:x" {
		t.Errorf("matches %+v, want a:x only", ms)
	}
	ok(reg.define(def("c", true, true, false)))
	if ms := ok(reg.matches(ev)); len(ms) != 1 || ms[0].key != "c:x" {
		t.Errorf("matches %+v, want the claim c:x alone", ms)
	}
	ok(reg.define(def("d", true, true, false)))
	if _, err := reg.matches(ev); !errors.Is(err, errClaims) || !strings.Contains(err.Error(), `"c" and "d"`) {
		t.Errorf("two claims: %v", err)
	}
	if _, err := reg.define(def("a", false, true, false)); !errors.Is(err, ErrDuplicate) {
		t.Errorf("a second a: %v", err)
	}
	boom := newRegistry()
	ok(boom.define(def("p", false, true, true)))
	if _, err := boom.matches(ev); err == nil || !strings.Contains(err.Error(), "p match: bad match") {
		t.Errorf("a panicking match: %v", err)
	}
	d := echo()
	d.Fold = func(State, event.Event) State { return State("{not json") }
	s, cause := fold(d, nil, ev)
	if f, bad := isFailed(s); !bad || cause == nil || f.Seq != ev.Seq() {
		t.Errorf("a fold to no JSON: state %s, cause %v", s, cause)
	}
}

// A page or window of a session the store does not hold is an error.
func TestReadsOfAnUnknownSession(t *testing.T) {
	r := record(t)
	s := r.svc(nil)
	if _, err := s.Page(bg, ui.Req{}, "nope"); err == nil {
		t.Error("Page of an unknown session")
	}
	if _, err := s.History(bg, ui.Req{}, "nope", Window{}); err == nil {
		t.Error("History of an unknown session")
	}
}

// A stream event id without a seq is its whole session; a view that fails
// draws nothing; Main is the main view.
func TestSmallHelpers(t *testing.T) {
	if got := sessionOf(stream.Event{ID: "s1"}); got != "s1" {
		t.Errorf("sessionOf = %q", got)
	}
	if got := must(ui.SafeHTML{}, errors.New("x")); got.String() != "" {
		t.Errorf("must of an error = %q", got)
	}
	if got, want := must(Main().HTML(ui.Req{}, Drawn{})), must(mainView.HTML(ui.Req{}, Drawn{})); got.String() != want.String() {
		t.Errorf("Main draws %q, the main view %q", got, want)
	}
}
