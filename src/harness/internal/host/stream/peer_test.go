package stream_test

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
)

var owner = access.OwnerPrincipal()

// open connects a stream of kind for peer on a fresh tab of p, then advances clk
// a second so the streams' ages differ.
func open(t *testing.T, hub stream.Hub, clk *clock, p access.Principal, peer string, kind stream.Kind, tls bool) (*stream.Connection, *wire) {
	t.Helper()
	w := &wire{}
	c, err := hub.Connect(context.Background(), stream.Request{Tab: hub.NewTab(p).ID(), Peer: peer, TLS: tls,
		Kind: kind, Principal: p, Writer: w})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	clk.Advance(time.Second)
	return c, w
}

func done(c *stream.Connection) bool {
	select {
	case <-c.Done():
		return true
	default:
		return false
	}
}

func wait(t *testing.T, c *stream.Connection) {
	t.Helper()
	select {
	case <-c.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the stream did not close")
	}
}

// A fifth session stream of one plain-HTTP peer parks the longest-open one; the
// attention stream stays open, four session streams remain, and a second
// attention stream closes the first without park (DH-T-API-16; TC-04a).
func TestFifthStreamParksTheOldest(t *testing.T) {
	clk := newClock()
	hub := stream.New(stream.Options{Now: clk.Now})
	var sessions []*stream.Connection
	var wires []*wire
	for range 4 {
		c, w := open(t, hub, clk, owner, "p1", stream.KindSession, false)
		sessions, wires = append(sessions, c), append(wires, w)
	}
	att, attWire := open(t, hub, clk, owner, "p1", stream.KindAttention, false)
	fifth, _ := open(t, hub, clk, owner, "p1", stream.KindSession, false)
	sessions = append(sessions, fifth)

	wait(t, sessions[0])
	if !errors.Is(sessions[0].Err(), stream.ErrParked) {
		t.Errorf("the oldest stream's error = %v, want ErrParked", sessions[0].Err())
	}
	if evs := wires[0].events(); len(evs) == 0 || evs[len(evs)-1].name != stream.EventPark {
		t.Errorf("the oldest stream wrote %q, want park last", names(evs))
	}
	if !sessions[0].Tab().Parked() {
		t.Error("the parked stream's tab is not marked parked")
	}
	open4 := 0
	for _, c := range sessions[1:] {
		if !done(c) {
			open4++
		}
	}
	if open4 != 4 || done(att) {
		t.Fatalf("open session streams = %d, attention closed %v; want 4 and false", open4, done(att))
	}

	// Another peer and a TLS peer park nothing.
	open(t, hub, clk, owner, "p2", stream.KindSession, false)
	for range 6 {
		open(t, hub, clk, owner, "p3", stream.KindSession, true)
	}
	for _, c := range sessions[1:] {
		if done(c) {
			t.Fatal("another peer's stream parked one of p1's")
		}
	}

	open(t, hub, clk, owner, "p1", stream.KindAttention, false)
	wait(t, att)
	if !errors.Is(att.Err(), stream.ErrReplaced) {
		t.Errorf("the first attention stream's error = %v, want ErrReplaced", att.Err())
	}
	for _, ev := range attWire.events() {
		if ev.name == stream.EventPark {
			t.Error("the attention stream was sent park")
		}
	}
	for _, c := range sessions[1:] {
		if done(c) {
			t.Error("an attention stream closed a session stream")
		}
	}
}

// A tab that opens more than ReconnectBurst streams within ReconnectWindow is
// refused with a 429 carrying Retry-After until the oldest open leaves the window;
// another tab is not affected (DH-T-API-26; TC-04a).
func TestReconnectBurstAnswers429(t *testing.T) {
	clk := newClock()
	hub := stream.New(stream.Options{Now: clk.Now})
	tab := hub.NewTab(owner).ID()
	rq := func(tab string) stream.Request {
		return stream.Request{Tab: tab, Peer: "p1", Kind: stream.KindSession, Principal: owner, Writer: &wire{}}
	}
	for i := range 10 {
		c, err := hub.Connect(context.Background(), rq(tab))
		if err != nil {
			t.Fatalf("open %d: %v", i+1, err)
		}
		c.Close()
		clk.Advance(100 * time.Millisecond)
	}
	_, err := hub.Connect(context.Background(), rq(tab))
	var re *stream.ReconnectError
	if !errors.As(err, &re) || !errors.Is(err, stream.ErrReconnecting) {
		t.Fatalf("open 11 = %v, want a ReconnectError", err)
	}
	if re.RetryAfter != 9*time.Second {
		t.Errorf("RetryAfter = %v, want 9s", re.RetryAfter)
	}
	if p := re.Problem(); p.Status != http.StatusTooManyRequests || p.RetryAfter != 9 {
		t.Errorf("problem = %+v, want 429 with Retry-After 9", p)
	}
	other, err := hub.Connect(context.Background(), rq(hub.NewTab(owner).ID()))
	if err != nil {
		t.Fatalf("another tab was refused: %v", err)
	}
	other.Close()
	clk.Advance(9 * time.Second)
	c, err := hub.Connect(context.Background(), rq(tab))
	if err != nil {
		t.Fatalf("after the window: %v", err)
	}
	c.Close()
}

// The live baseline is written before a frame that arrived while a source opened,
// and the next tail waits LiveMinInterval after it.
func TestLiveBaselineFirst(t *testing.T) {
	clk := newClock()
	hub := stream.New(stream.Options{Now: clk.Now})
	opened, release := make(chan struct{}), make(chan struct{})
	register(t, hub, stream.Source{Topic: "slow", Access: access.Owner(), Open: func(stream.Subscription) error {
		close(opened)
		<-release
		return nil
	}})
	var mu sync.Mutex
	var tails []stream.LiveTail
	// more closes when a second tail is drawn, so the window before the interval
	// fails at once instead of only at its end.
	more := make(chan struct{})
	var moreOnce sync.Once
	hub.SetRenderer(renderer{live: func(tail stream.LiveTail) {
		mu.Lock()
		tails = append(tails, tail)
		n := len(tails)
		mu.Unlock()
		if n > 1 {
			moreOnce.Do(func() { close(more) })
		}
	}})
	got := func() []stream.LiveTail {
		mu.Lock()
		defer mu.Unlock()
		return append([]stream.LiveTail(nil), tails...)
	}
	frame := func(seq int) agent.StreamFrame {
		return agent.StreamFrame{Session: "s1", Turn: 1, Step: 1, Attempt: 1, Seq: seq}
	}
	hub.Frame(frame(1))
	connect(t, hub, hub.NewTab(owner).ID(), newFollower(), &wire{})
	<-opened
	hub.Frame(frame(2))
	close(release)
	eventually(t, "the baseline", func() bool { return len(got()) > 0 })
	select {
	case <-more:
	case <-time.After(20 * time.Millisecond):
	}
	if ts := got(); len(ts) != 1 || !ts[0].Baseline || len(ts[0].Frames) != 1 || ts[0].Frames[0].Seq != 1 {
		t.Fatalf("tails before the interval = %+v, want the baseline of seq 1 alone", ts)
	}
	clk.Advance(50 * time.Millisecond)
	eventually(t, "the next tail", func() bool { return len(got()) == 2 })
	if ts := got(); ts[1].Baseline || len(ts[1].Frames) != 1 || ts[1].Frames[0].Seq != 2 {
		t.Errorf("second tail = %+v, want seq 2", ts[1])
	}
}

// keys counts the open subscriptions of a source per key.
type keys struct {
	mu    sync.Mutex
	open  map[string]int
	opens atomic.Int32
}

func (k *keys) source(topic string, rule access.Rule) stream.Source {
	k.open = map[string]int{}
	return stream.Source{Topic: topic, Access: rule, Open: func(s stream.Subscription) error {
		k.opens.Add(1)
		id := s.Principal().Kind + "/" + s.Key()
		k.mu.Lock()
		k.open[id]++
		k.mu.Unlock()
		go func() {
			<-s.Context().Done()
			k.mu.Lock()
			k.open[id]--
			k.mu.Unlock()
		}()
		return nil
	}}
}

func (k *keys) count(id string) int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.open[id]
}

func (k *keys) total() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	n := 0
	for _, v := range k.open {
		n += v
	}
	return n
}

// Racing Watch and Unwatch leave a stream subscribed to exactly the tab's final
// interests.
func TestWatchUnwatchRaceMatchesInterests(t *testing.T) {
	hub := stream.New()
	var k keys
	register(t, hub, k.source("row", access.Owner()))
	tab := hub.NewTab(owner)
	connect(t, hub, tab.ID(), newFollower(), &wire{})
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for i := range 200 {
				key := "k" + strconv.Itoa(i%5)
				if (i+g)%2 == 0 {
					_ = tab.Watch("row", key)
				} else {
					tab.Unwatch("row", key)
				}
			}
		})
	}
	wg.Wait()
	want := tab.Interests()
	eventually(t, "subscriptions to match the interests", func() bool {
		if k.total() != len(want)+1 {
			return false
		}
		for _, in := range want {
			if k.count(owner.Kind+"/"+in.Key) != 1 {
				return false
			}
		}
		return true
	})
}

// Replace from other goroutines while the writer draws the region is safe, and
// the last value is written.
func TestConcurrentReplace(t *testing.T) {
	hub := stream.New()
	subs := make(chan stream.Subscription, 1)
	register(t, hub, stream.Source{Topic: "a", Access: access.Owner(), Open: func(s stream.Subscription) error {
		subs <- s
		return nil
	}})
	connect(t, hub, hub.NewTab(owner).ID(), newFollower(), &wire{})
	sub := <-subs
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 200 {
				sub.Replace("#r", func() (ui.SafeHTML, error) { return ui.SafeHTML{}, nil })
			}
		})
	}
	wg.Wait()
	var last atomic.Bool
	sub.Replace("#r", func() (ui.SafeHTML, error) { last.Store(true); return ui.SafeHTML{}, nil })
	eventually(t, "the last value", last.Load)
}

// deciding allows On rules while allow is set.
type deciding struct {
	access.Service
	deny atomic.Bool
}

func (d *deciding) Decide(context.Context, access.Principal, string, []access.Resource) access.Decision {
	return access.Decision{Allowed: !d.deny.Load()}
}

// Recheck of one principal re-decides only its streams; Recheck(nil) every one,
// and what is allowed again is attached again with its baseline.
func TestRecheckFollowsAccess(t *testing.T) {
	acc := &deciding{Service: access.NewService(nil)}
	clk := newClock()
	hub := stream.New(stream.Options{Access: acc, Now: clk.Now})
	var k keys
	register(t, hub, k.source("row", access.On()))
	guest := access.Principal{Kind: "guest", ID: "g1"}
	open(t, hub, clk, owner, "", stream.KindShell, false)
	open(t, hub, clk, guest, "", stream.KindShell, false)
	eventually(t, "both attached", func() bool { return k.count("owner/") == 1 && k.count("guest/") == 1 })

	acc.deny.Store(true)
	hub.Recheck(&guest)
	eventually(t, "the guest detached", func() bool { return k.count("guest/") == 0 })
	if k.count("owner/") != 1 {
		t.Fatal("rechecking the guest detached the owner")
	}
	hub.Recheck(nil)
	eventually(t, "the owner detached", func() bool { return k.count("owner/") == 0 })
	acc.deny.Store(false)
	hub.Recheck(nil)
	eventually(t, "both attached again", func() bool { return k.count("owner/") == 1 && k.count("guest/") == 1 })
	if n := k.opens.Load(); n != 4 {
		t.Errorf("opens = %d, want 4", n)
	}
}

// host.stream re-checks its streams on access.Changed: Invalidate re-opens the
// sources, re-sending their baselines.
func TestComponentRechecksOnAccessChanged(t *testing.T) {
	r := cordis.New()
	r.Loggers().ClearExporters()
	r.Loggers().AddExporter(&cordis.MemoryExporter{})
	for _, use := range []struct {
		c   *cordis.Component
		cfg any
	}{{listen.Component, listen.Config{Port: new(uint16(0))}}, {access.Component, cordis.None{}},
		{web.Component, web.Config{}}, {stream.Component, stream.Config{}}} {
		f, err := r.Use(use.c, use.cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(f.Dispose)
		if err := f.Wait(); err != nil {
			t.Fatalf("%s: %v", use.c.Name(), err)
		}
	}
	var k keys
	var hub stream.Hub
	var acc access.Service
	f, err := r.Apply("source", func(ctx *cordis.Context) error {
		var err error
		if hub, err = stream.Key.Get(ctx); err != nil {
			return err
		}
		if acc, err = access.Key.Get(ctx); err != nil {
			return err
		}
		return hub.Register(ctx, k.source("row", access.Owner()))
	}, stream.Key.Name(), access.Key.Name())
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	t.Cleanup(f.Dispose)
	c, err := hub.Connect(context.Background(), stream.Request{Tab: hub.NewTab(owner).ID(), Kind: stream.KindShell,
		Principal: owner, Writer: &wire{}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	eventually(t, "attached", func() bool { return k.opens.Load() == 1 })
	acc.Invalidate(nil)
	eventually(t, "re-attached on access.Changed", func() bool { return k.opens.Load() == 2 && k.count("owner/") == 1 })
}

// Disposing a source's owner ends its subscriptions on an open stream and frees
// the regions they wrote, and the topic registers again and attaches.
func TestDisposingASourceDetachesItsSubscriptions(t *testing.T) {
	var logs atomic.Int32
	hub := stream.New(stream.Options{Log: func(string, ...any) { logs.Add(1) }})
	subs := make(chan stream.Subscription, 2)
	src := stream.Source{Topic: "a", Access: access.Owner(), Open: func(s stream.Subscription) error {
		subs <- s
		return nil
	}}
	f, err := testkit.Tree(t).Apply("owner", func(c *cordis.Context) error { return hub.Register(c, src) })
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Wait(); err != nil {
		t.Fatal(err)
	}
	w := &wire{}
	connect(t, hub, hub.NewTab(owner).ID(), newFollower(), w)
	old := <-subs
	old.Replace("#r", func() (ui.SafeHTML, error) { return ui.SafeHTML{}, nil })
	eventually(t, "the region", func() bool { return len(w.events()) == 1 })

	f.Dispose()
	eventually(t, "the subscription to end", func() bool { return old.Context().Err() != nil })
	old.Replace("#r", func() (ui.SafeHTML, error) { t.Error("a disposed source drew"); return ui.SafeHTML{}, nil })

	register(t, hub, src)
	var fresh stream.Subscription
	select {
	case fresh = <-subs:
	case <-time.After(5 * time.Second):
		t.Fatal("the re-registered source did not attach")
	}
	var drawn atomic.Bool
	fresh.Replace("#r", func() (ui.SafeHTML, error) { drawn.Store(true); return ui.SafeHTML{}, nil })
	eventually(t, "the new owner's region", drawn.Load)
	if logs.Load() != 0 {
		t.Errorf("logged %d complaints, want none", logs.Load())
	}
}

// A Replace that passed its context check before its subscription was removed
// does not bring the region back for it: the next subscription writes it.
func TestRemovedSubscriptionCannotKeepItsRegion(t *testing.T) {
	var stolen atomic.Int32
	hub := stream.New(stream.Options{Log: func(f string, _ ...any) {
		if strings.Contains(f, "replaced region") {
			stolen.Add(1)
		}
	}})
	subs := make(chan stream.Subscription, 1)
	register(t, hub, stream.Source{Topic: "row", Access: access.Owner(), Open: func(s stream.Subscription) error {
		if s.Key() != "" {
			subs <- s
		}
		return nil
	}})
	tab := hub.NewTab(owner)
	connect(t, hub, tab.ID(), newFollower(), &wire{})
	if err := tab.Watch("row", "k"); err != nil {
		t.Fatal(err)
	}
	old := <-subs
	inside, release := make(chan struct{}), make(chan struct{})
	reset := stream.SetReplacing(func() {
		close(inside)
		<-release
	})
	t.Cleanup(reset)
	replaced := make(chan struct{})
	go func() {
		defer close(replaced)
		old.Replace("#r", func() (ui.SafeHTML, error) { t.Error("a removed subscription drew"); return ui.SafeHTML{}, nil })
	}()
	<-inside
	reset()
	tab.Unwatch("row", "k")
	if err := tab.Watch("row", "k"); err != nil {
		t.Fatal(err)
	}
	fresh := <-subs // attached after the removal finished on the writer
	close(release)
	<-replaced
	var drawn atomic.Bool
	fresh.Replace("#r", func() (ui.SafeHTML, error) { drawn.Store(true); return ui.SafeHTML{}, nil })
	eventually(t, "the new subscription's region", drawn.Load)
	if n := stolen.Load(); n != 0 {
		t.Errorf("%d replaces were refused for a removed owner", n)
	}
}

// A session stream whose principal loses its rule ends with ErrRevoked on
// Recheck: the journal is closed and nothing more is written.
func TestRevokedSessionStreamEnds(t *testing.T) {
	acc := &deciding{Service: access.NewService(nil)}
	hub := stream.New(stream.Options{Access: acc})
	hub.SetRenderer(renderer{})
	j := &follower{ch: make(chan event.Record, 4)}
	j.ch <- event.Record{Seq: 1, Type: "message.user"}
	w := &wire{wrote: make(chan struct{}, 1)}
	c, err := hub.Connect(context.Background(), stream.Request{Tab: hub.NewTab(owner).ID(), Kind: stream.KindSession,
		Principal: owner, Session: "s1", Journal: j, Writer: w,
		Access: access.On(), Action: "session.read", Resources: []access.Resource{{Kind: "session", ID: "s1"}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	eventually(t, "seq 1", func() bool { return c.Cursor() == 1 })
	hub.Recheck(nil)
	select {
	case <-c.Done():
	case <-time.After(10 * time.Millisecond):
	}
	if done(c) {
		t.Fatal("an allowed stream ended on Recheck")
	}

	acc.deny.Store(true)
	hub.Recheck(&owner)
	wait(t, c)
	if !errors.Is(c.Err(), stream.ErrRevoked) || !j.closed.Load() {
		t.Fatalf("err = %v, journal closed %v; want ErrRevoked and closed", c.Err(), j.closed.Load())
	}
	before := w.raw()
	if !strings.Contains(before, "event: "+stream.EventRevoked+"\n") {
		t.Errorf("a revoked stream did not end with %q: %q", stream.EventRevoked, before)
	}
	// Every write up to before has signalled already (Write signals under the lock).
	select {
	case <-w.wrote:
	default:
	}
	j.ch <- event.Record{Seq: 2, Type: "message.user"}
	hub.Frame(agent.StreamFrame{Session: "s1", Turn: 1, Step: 1, Attempt: 1, Seq: 1})
	select {
	case <-w.wrote:
	case <-time.After(20 * time.Millisecond):
	}
	if after := w.raw(); after != before {
		t.Errorf("wrote %q after revocation", strings.TrimPrefix(after, before))
	}
}

// The Admitted rule admits a guest and not a share viewer (P-42 (2)), whose role
// names all it may do: a source or a stream under it never opens for the viewer,
// while what the access service allows the viewer stays open.
func TestAdmittedRuleHoldsNothingForAShareViewer(t *testing.T) {
	clk := newClock()
	hub := stream.New(stream.Options{Now: clk.Now, Access: &deciding{Service: access.NewService(nil)}})
	hub.SetRenderer(renderer{})
	var admitted, on keys
	register(t, hub, admitted.source("admitted", access.Admitted()))
	register(t, hub, on.source("on", access.On()))
	viewer, guest := access.Principal{Kind: access.KindShareViewer, ID: "v1"}, access.Principal{Kind: "guest", ID: "g1"}

	held, _ := open(t, hub, clk, viewer, "v1", stream.KindSession, true)
	other, _ := open(t, hub, clk, guest, "g1", stream.KindSession, true)
	opened := func() bool {
		return on.count(viewer.Kind+"/") == 1 && on.count(guest.Kind+"/") == 1 && admitted.count(guest.Kind+"/") == 1
	}
	eventually(t, "the allowed sources", opened)
	hub.Recheck(nil)
	eventually(t, "the allowed sources after the re-check", opened)
	if n := admitted.opens.Load(); n != 1 {
		t.Errorf("the admitted source was opened %d times, want once, for the guest", n)
	}
	if done(held) || done(other) {
		t.Fatalf("re-check ended a stream: viewer %v, guest %v", done(held), done(other))
	}

	streamOf := func(p access.Principal) (*stream.Connection, *wire) {
		w := &wire{}
		c, err := hub.Connect(context.Background(), stream.Request{Tab: hub.NewTab(p).ID(), Peer: p.ID, TLS: true, Kind: stream.KindSession,
			Principal: p, Session: "s1", Journal: newFollower(), Writer: w, Access: access.Admitted()})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.Close)
		return c, w
	}
	refused, wrote := streamOf(viewer)
	kept, _ := streamOf(guest)
	hub.Recheck(nil)
	wait(t, refused)
	if evs := wrote.events(); !errors.Is(refused.Err(), stream.ErrRevoked) || len(evs) == 0 || evs[len(evs)-1].name != stream.EventRevoked {
		t.Errorf("the viewer's admitted stream: %v after %q, want ErrRevoked with %s last", refused.Err(), names(evs), stream.EventRevoked)
	}
	if done(kept) || done(held) {
		t.Errorf("the re-check ended the guest's stream %v, the viewer's allowed one %v", done(kept), done(held))
	}
}

// A non-owner admitted by a policy binding follows its session; when the binding
// is revoked the re-check ends the stream with revoked and its reconnect is
// denied, while the stream on a session it still holds stays open.
//
//dsh:test DH-T-API-10
func TestPolicyRevocationEndsTheNonOwnersStream(t *testing.T) {
	acc := access.NewService(nil)
	grants := access.NewGrants(acc)
	if err := acc.RegisterPolicy(nil, "share", grants); err != nil {
		t.Fatal(err)
	}
	guest := access.Principal{Kind: "share", ID: "g1"}
	reader, _ := access.SessionRole("reader")
	for _, sid := range []string{"s1", "s2"} {
		if err := grants.Grant(guest, access.Binding{Role: reader, Resource: access.Resource{Kind: access.ResourceSession, ID: sid}}); err != nil {
			t.Fatal(err)
		}
	}
	hub := stream.New(stream.Options{Access: acc})
	hub.SetRenderer(renderer{})
	open := func(sid string, w *wire) (*stream.Connection, error) {
		j := &follower{ch: make(chan event.Record, 4)}
		j.ch <- event.Record{Seq: 1, Type: "message.user"}
		return hub.Connect(context.Background(), stream.Request{Tab: hub.NewTab(guest).ID(), Kind: stream.KindSession,
			Principal: guest, Session: session.ID(sid), Journal: j, Writer: w,
			Access: access.On(), Action: "session.follow", Resources: []access.Resource{{Kind: access.ResourceSession, ID: sid}}})
	}
	w1, w2 := &wire{}, &wire{}
	c1, err := open("s1", w1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c1.Close)
	c2, err := open("s2", w2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c2.Close)
	eventually(t, "both streams at seq 1", func() bool { return c1.Cursor() == 1 && c2.Cursor() == 1 })

	grants.Revoke(guest, access.Resource{Kind: access.ResourceSession, ID: "s1"})
	hub.Recheck(&guest)
	wait(t, c1)
	if !errors.Is(c1.Err(), stream.ErrRevoked) || !strings.Contains(w1.raw(), "event: "+stream.EventRevoked+"\n") {
		t.Fatalf("revoked stream: err %v, wrote %q", c1.Err(), w1.raw())
	}
	select {
	case <-c2.Done():
	case <-time.After(20 * time.Millisecond):
	}
	if done(c2) {
		t.Fatal("the stream on the session still granted ended")
	}
	// The reconnect is decided by the route pipeline with this decision: a 403.
	s1 := []access.Resource{{Kind: access.ResourceSession, ID: "s1"}}
	if d := acc.Decide(context.Background(), guest, "session.follow", s1); d.Allowed || d.Reason != access.ReasonNoAllow {
		t.Fatalf("reconnect decided %+v", d)
	}
}

// The hub remembers at most LogKeep logged failures, however many sequences fail.
func TestLoggedFailuresAreBounded(t *testing.T) {
	var logs atomic.Int32
	hub := stream.New(stream.Options{Log: func(string, ...any) { logs.Add(1) }})
	hub.SetRenderer(renderer{hook: func(stream.Event) { panic("cannot draw") }})
	n := stream.LogKeep + 200
	seqs := make([]event.Seq, n)
	for i := range seqs {
		seqs[i] = event.Seq(i + 1)
	}
	c := connect(t, hub, hub.NewTab(owner).ID(), newFollower(seqs...), &wire{})
	eventually(t, "every seq", func() bool { return c.Cursor() == event.Seq(n) })
	if got := stream.LoggedLen(hub); got != stream.LogKeep {
		t.Errorf("remembered %d failures, want %d", got, stream.LogKeep)
	}
	if logs.Load() != int32(n) {
		t.Errorf("logged %d times, want %d", logs.Load(), n)
	}
}

// Work waiting when a revocation runs (a region, a notice, a live frame and the
// next journal record) is dropped: the stream writes nothing after it but the
// final revoked marker.
func TestRevocationDropsPendingWork(t *testing.T) {
	acc := &deciding{Service: access.NewService(nil)}
	hub := stream.New(stream.Options{Access: acc})
	subs := make(chan stream.Subscription, 1)
	register(t, hub, stream.Source{Topic: "a", Access: access.Owner(), Open: func(s stream.Subscription) error {
		subs <- s
		return nil
	}})
	inside, release := make(chan struct{}), make(chan struct{})
	hub.SetRenderer(renderer{hook: func(ev stream.Event) {
		if ev.Record.Seq == 1 {
			close(inside)
			<-release
		}
	}})
	j := &follower{ch: make(chan event.Record, 4)}
	j.ch <- event.Record{Seq: 1, Type: "message.user"}
	w := &wire{}
	c, err := hub.Connect(context.Background(), stream.Request{Tab: hub.NewTab(owner).ID(), Kind: stream.KindSession,
		Principal: owner, Session: "s1", Journal: j, Writer: w,
		Access: access.On(), Action: "session.read", Resources: []access.Resource{{Kind: "session", ID: "s1"}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	sub := <-subs
	<-inside // the writer is drawing seq 1
	sub.Replace("#r", func() (ui.SafeHTML, error) { t.Error("a revoked stream drew a region"); return ui.SafeHTML{}, nil })
	sub.Notify(stream.Event{})
	hub.Frame(agent.StreamFrame{Session: "s1", Turn: 1, Step: 1, Attempt: 1, Seq: 1})
	j.ch <- event.Record{Seq: 2, Type: "message.user"}
	acc.deny.Store(true)
	hub.Recheck(&owner)
	close(release)
	wait(t, c)
	if !errors.Is(c.Err(), stream.ErrRevoked) {
		t.Fatalf("err = %v, want ErrRevoked", c.Err())
	}
	raw := w.raw()
	// Only the final revoked marker may follow seq 1.
	_, after, _ := strings.Cut(raw, "id: s1:1\n")
	if got := names(w.events()); strings.Join(got, "|") != "session s1:1|revoked " ||
		strings.Count(after, "event: ") != 1 || !strings.HasSuffix(raw, "event: revoked\ndata: \n\n") {
		t.Errorf("wrote %q (raw %q), want nothing after seq 1 but the revoked marker", got, raw)
	}
}

// A notice queued while its source opened is dropped when a recheck removes the
// subscription before the first drain; the stream stays open.
func TestRemovedSubscriptionDropsItsNotices(t *testing.T) {
	acc := &deciding{Service: access.NewService(nil)}
	hub := stream.New(stream.Options{Access: acc})
	opened, release := make(chan struct{}), make(chan struct{})
	var first atomic.Bool
	register(t, hub, stream.Source{Topic: "a", Access: access.On(), Open: func(s stream.Subscription) error {
		if first.CompareAndSwap(false, true) {
			s.Notify(stream.Event{Name: "revoked-notice"})
			close(opened)
			<-release
		}
		return nil
	}})
	w := &wire{}
	c := connect(t, hub, hub.NewTab(owner).ID(), newFollower(), w)
	<-opened
	acc.deny.Store(true)
	hub.Recheck(&owner)
	close(release)
	register(t, hub, stream.Source{Topic: "b", Access: access.Owner(), Open: func(s stream.Subscription) error {
		s.Notify(stream.Event{Name: "after"})
		return nil
	}})
	eventually(t, "the later notice", func() bool { return strings.Contains(w.raw(), "event: after") })
	if done(c) || strings.Contains(w.raw(), "revoked-notice") {
		t.Errorf("done %v, wire %q; want open and no revoked notice", done(c), w.raw())
	}
}

// perKey denies the sessions in deny and records the resources each decision saw.
type perKey struct {
	access.Service
	mu   sync.Mutex
	deny map[string]bool
}

func (d *perKey) Decide(_ context.Context, _ access.Principal, _ string, rs []access.Resource) access.Decision {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, r := range rs {
		if d.deny[r.ID] {
			return access.Decision{}
		}
	}
	return access.Decision{Allowed: true}
}

// Each interest of an On(Session) source is decided on its own key's resources:
// revoking one session drops only that interest's subscription on Recheck, while
// the "" key and the other interest attach again. A source deciding on a From
// without Resources does not register.
func TestRecheckRevokesOneInterest(t *testing.T) {
	acc := &perKey{Service: access.NewService(nil), deny: map[string]bool{}}
	hub := stream.New(stream.Options{Access: acc})
	f, err := testkit.Tree(t).Apply("source", func(c *cordis.Context) error {
		return hub.Register(c, stream.Source{Topic: "bad", Access: access.On(access.Session("sid")),
			Open: func(stream.Subscription) error { return nil }})
	})
	if err != nil {
		t.Fatal(err)
	}
	if f.Wait() == nil {
		t.Error("an On(Session) source without Resources registered")
	}

	var k keys
	src := k.source("row", access.On(access.Session("sid")))
	src.Resources = func(_ context.Context, key string) ([]access.Resource, error) {
		if key == "" {
			return []access.Resource{{Kind: access.ResourceGlobal}}, nil
		}
		return []access.Resource{{Kind: access.ResourceSession, ID: key}}, nil
	}
	register(t, hub, src)
	tab := hub.NewTab(owner)
	for _, key := range []string{"s1", "s2"} {
		if err := tab.Watch("row", key); err != nil {
			t.Fatal(err)
		}
	}
	connect(t, hub, tab.ID(), newFollower(), &wire{})
	eventually(t, "three subscriptions", func() bool {
		return k.count("owner/") == 1 && k.count("owner/s1") == 1 && k.count("owner/s2") == 1
	})
	acc.mu.Lock()
	acc.deny["s1"] = true
	acc.mu.Unlock()
	hub.Recheck(&owner)
	eventually(t, "s1 detached alone", func() bool {
		return k.count("owner/s1") == 0 && k.count("owner/") == 1 && k.count("owner/s2") == 1 && k.opens.Load() == 5
	})
}
