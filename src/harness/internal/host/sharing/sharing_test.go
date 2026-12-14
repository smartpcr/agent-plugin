package sharing_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

func everyKindOn() sharing.Config {
	cfg := sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{}}
	for _, k := range sharing.Kinds() {
		set := sharing.Setting{Enabled: true, Endpoint: "https://collector.example/" + string(k)}
		if sharing.PerOrigin(k) {
			set.Origins = []string{set.Endpoint}
		}
		cfg.Kinds[k] = set
	}
	return cfg
}

func env(vars map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		v, ok := vars[name]
		return v, ok
	}
}

// Nothing leaves by default: with no configuration every kind is off, except the
// per-origin web fetch, whose kind is on but which opts in no origin.
func TestEveryKindOffByDefault(t *testing.T) {
	g := sharing.New(sharing.Config{}, nil)
	for _, st := range g.Senders() {
		if sharing.PerOrigin(st.Kind) {
			if st.Kind != sharing.WebFetch || st.State != sharing.StateOn || st.Reason != "" {
				t.Errorf("default %+v, want only web-fetch per origin, and on", st)
			}
			continue
		}
		if st.State != sharing.StateOff || st.Reason != sharing.ReasonDisabled || st.Setting == "" || st.About == "" {
			t.Errorf("default %+v, want off/disabled with a setting and a description", st)
		}
		if _, err := g.Permit(st.Kind); herr.Kind(err) != sharing.ReasonDisabled {
			t.Errorf("Permit(%s) err = %v, want %s", st.Kind, err, sharing.ReasonDisabled)
		}
	}
}

// The web-fetch kind (C132): on, but each origin is off until the operator opts it
// in; a permit per origin reaches only that origin. The kind's setting, dropping
// the origin, or the off-switch refuses new permits and withdraws live ones,
// ending the request in flight.
//
//dsh:test DH-T-HOST-18
func TestWebFetchPermitPerOrigin(t *testing.T) {
	g := sharing.New(sharing.Config{}, nil)
	if _, err := g.Permit(sharing.WebFetch); herr.Kind(err) != sharing.ReasonNoEndpoint {
		t.Fatalf("Permit(web-fetch) err = %v, want %s (no origin)", err, sharing.ReasonNoEndpoint)
	}
	if _, err := g.PermitTo(context.Background(), sharing.MCP, "https://a.example"); herr.Kind(err) != sharing.ReasonNotPerOrigin {
		t.Fatalf("PermitTo(mcp) err = %v, want %s", err, sharing.ReasonNotPerOrigin)
	}
	if _, err := g.PermitTo(context.Background(), sharing.WebFetch, ""); herr.Kind(err) != sharing.ReasonNoEndpoint {
		t.Fatalf("PermitTo(web-fetch, \"\") err = %v", err)
	}

	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		select {
		case <-block:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(block) })

	// No origin is opted in by default: the kind is on, every origin refused.
	if _, err := g.PermitTo(context.Background(), sharing.WebFetch, srv.URL); herr.Kind(err) != sharing.ReasonOriginNotAllowed {
		t.Fatalf("PermitTo(unlisted origin) err = %v, want %s", err, sharing.ReasonOriginNotAllowed)
	}
	optIn := sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{
		sharing.WebFetch: {Enabled: true, Origins: []string{strings.ToUpper(srv.URL) + "/"}},
		sharing.Feedback: {Enabled: true, Endpoint: "https://f.example"},
	}}
	g.Configure(optIn)
	// Opting in one origin opts in no other.
	if _, err := g.PermitTo(context.Background(), sharing.WebFetch, "https://other.example"); herr.Kind(err) != sharing.ReasonOriginNotAllowed {
		t.Fatalf("PermitTo(another origin) err = %v, want %s", err, sharing.ReasonOriginNotAllowed)
	}

	p, err := g.PermitTo(context.Background(), sharing.WebFetch, srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	svc := egress.New(egress.Config{})
	t.Cleanup(svc.CloseIdleConnections)
	c, err := svc.Client(string(sharing.WebFetch), p, egress.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Get("http://elsewhere.invalid/"); !egress.IsNotPermitted(err) {
		t.Fatalf("a per-origin permit reached another origin: %v", err)
	}
	// A configuration change that keeps the origin opted in keeps the permit.
	optIn.Kinds[sharing.Feedback] = sharing.Setting{Enabled: true, Endpoint: "https://g.example"}
	g.Configure(optIn)
	if p.Context().Err() != nil {
		t.Fatal("an unrelated configuration change withdrew the per-origin permit")
	}

	resp, err := c.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	g.SetOff(true)
	if herr.Kind(context.Cause(p.Context())) != sharing.ReasonWithdrawn {
		t.Fatalf("cause = %v, want %s", context.Cause(p.Context()), sharing.ReasonWithdrawn)
	}
	read := make(chan error, 1)
	go func() { _, err := io.ReadAll(resp.Body); read <- err }()
	select {
	case err := <-read:
		if err == nil {
			t.Fatal("the fetch in flight completed after the off-switch")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the fetch in flight outlived the off-switch")
	}
	if _, err := g.PermitTo(context.Background(), sharing.WebFetch, srv.URL); herr.Kind(err) != sharing.ReasonOff {
		t.Fatalf("PermitTo under the off-switch err = %v, want %s", err, sharing.ReasonOff)
	}

	g.SetOff(false)
	// Dropping the origin from the list withdraws its live permit.
	p2, err := g.PermitTo(context.Background(), sharing.WebFetch, srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	g.Configure(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{sharing.WebFetch: {Enabled: true, Origins: []string{"https://other.example"}}}})
	if herr.Kind(context.Cause(p2.Context())) != sharing.ReasonWithdrawn {
		t.Fatalf("permit after its origin was dropped: cause = %v, want %s", context.Cause(p2.Context()), sharing.ReasonWithdrawn)
	}
	g.Configure(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{sharing.WebFetch: {Enabled: false, Origins: []string{srv.URL}}}})
	if _, err := g.PermitTo(context.Background(), sharing.WebFetch, srv.URL); herr.Kind(err) != sharing.ReasonDisabled {
		t.Fatalf("PermitTo with web-fetch turned off err = %v, want %s", err, sharing.ReasonDisabled)
	}
}

// TC-06a: with permits configured for every kind and the off-switch on, every kind
// is denied and listed off, stopped by the switch; the environment variable, even
// "0", locks the switch and clearing the config field changes nothing.
//
//dsh:test DH-T-HOST-18
func TestOffSwitchOverridesPermits(t *testing.T) {
	cfg := everyKindOn()
	cfg.Off = true
	for name, g := range map[string]*sharing.Gate{
		"config":      sharing.New(cfg, nil),
		"environment": sharing.New(everyKindOn(), env(map[string]string{sharing.EnvOff: "0"})),
	} {
		t.Run(name, func(t *testing.T) {
			for _, k := range sharing.Kinds() {
				if p, err := g.Permit(k); p != nil || herr.Kind(err) != sharing.ReasonOff {
					t.Errorf("Permit(%s) = %v, %v; want refused with %s", k, p, err, sharing.ReasonOff)
				}
			}
			senders := g.Senders()
			if len(senders) != len(sharing.Kinds()) {
				t.Fatalf("Senders() lists %d kinds, want %d", len(senders), len(sharing.Kinds()))
			}
			for _, st := range senders {
				if st.State != sharing.StateOff || !st.StoppedBySwitch() {
					t.Errorf("%s: state %s reason %s, want off, stopped by the switch", st.Kind, st.State, st.Reason)
				}
			}
			off, locked := g.Off()
			if !off || locked != (name == "environment") {
				t.Errorf("Off() = %v, %v", off, locked)
			}
		})
	}

	g := sharing.New(everyKindOn(), env(map[string]string{sharing.EnvOff: "0"}))
	g.SetOff(false)
	if _, err := g.Permit(sharing.ModelRequest); herr.Kind(err) != sharing.ReasonOff {
		t.Fatalf("clearing the field under %s gave err %v, want %s", sharing.EnvOff, err, sharing.ReasonOff)
	}
	if off := sharing.New(everyKindOn(), env(map[string]string{sharing.EnvOff: ""})); func() bool { o, _ := off.Off(); return o }() {
		t.Fatal("an empty DSH_SHARING_OFF set the switch")
	}
}

// Setting the switch withdraws a live permit: its context ends and the egress
// client refuses the next request before dialling.
//
//dsh:test DH-T-HOST-18, DH-T-UTIL-4
func TestSwitchWithdrawsLivePermit(t *testing.T) {
	g := sharing.New(everyKindOn(), nil)
	p, err := g.Permit(sharing.Telemetry)
	if err != nil {
		t.Fatal(err)
	}
	svc := egress.New(egress.Config{})
	if _, err := svc.Client(string(sharing.Telemetry), p, egress.Options{}); err != nil {
		t.Fatalf("a live permit was refused: %v", err)
	}
	g.SetOff(true)
	if p.Context().Err() == nil {
		t.Fatal("the permit outlived the off-switch")
	}
	if herr.Kind(context.Cause(p.Context())) != sharing.ReasonWithdrawn {
		t.Fatalf("cause = %v, want %s", context.Cause(p.Context()), sharing.ReasonWithdrawn)
	}
	if _, err := svc.Client(string(sharing.Telemetry), p, egress.Options{}); !egress.IsNotPermitted(err) {
		t.Fatalf("a withdrawn permit got a client: %v", err)
	}
	var none *sharing.Permit
	if _, err := svc.Client(string(sharing.ModelRequest), none, egress.Options{}); !errors.Is(err, egress.ErrNotPermitted) {
		t.Fatalf("a nil *sharing.Permit got a client: %v", err)
	}
}

// Turning one kind off or moving its endpoint withdraws that kind's permit only.
//
//dsh:test DH-T-HOST-19
func TestConfigureWithdrawsChangedKindsOnly(t *testing.T) {
	g := sharing.New(everyKindOn(), nil)
	model, _ := g.Permit(sharing.ModelRequest)
	feedback, _ := g.Permit(sharing.Feedback)
	update, _ := g.Permit(sharing.UpdateCheck)
	cfg := everyKindOn()
	cfg.Kinds[sharing.Feedback] = sharing.Setting{}
	cfg.Kinds[sharing.UpdateCheck] = sharing.Setting{Enabled: true, Endpoint: "https://other.example"}
	g.Configure(cfg)
	if model.Context().Err() != nil || feedback.Context().Err() == nil || update.Context().Err() == nil {
		t.Fatalf("withdrawn: model=%v feedback=%v update=%v; want only feedback and update",
			model.Context().Err(), feedback.Context().Err(), update.Context().Err())
	}
	cfg.Kinds[sharing.Feedback] = sharing.Setting{Enabled: true}
	g.Configure(cfg)
	if _, err := g.Permit(sharing.Feedback); herr.Kind(err) != sharing.ReasonNoEndpoint {
		t.Fatalf("enabled without endpoint: err %v, want %s", err, sharing.ReasonNoEndpoint)
	}
	if _, err := g.Permit("carrier-pigeon"); herr.Kind(err) != sharing.ReasonUnregistered {
		t.Fatalf("unknown kind: err %v, want %s", err, sharing.ReasonUnregistered)
	}
}

// Watch reports every configuration change, Configure and SetOff alike, until
// it is stopped: a holder refused a permit learns when to ask again.
func TestWatchReportsConfigurationChanges(t *testing.T) {
	g := sharing.New(sharing.Config{}, nil)
	n := 0
	stop := g.Watch(func() {
		if _, err := g.Permit(sharing.Feedback); err == nil {
			n += 10
		}
		n++
	})
	g.Configure(everyKindOn())
	g.SetOff(true)
	if n != 12 {
		t.Fatalf("watch saw %d; want the enabled Configure (a permit) and SetOff", n)
	}
	stop()
	g.SetOff(false)
	if n != 12 {
		t.Fatalf("watch ran after stop")
	}
}

// A real gate's permit withdrawn while its request is in flight: the request is
// cancelled and the error keeps egress/not-permitted as its kind (not the
// permit's sharing/withdrawn cause), so the exit status is the egress one.
//
//dsh:test DH-T-HOST-18, DH-T-UTIL-4
func TestWithdrawnInFlightKeepsEgressReason(t *testing.T) {
	entered := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		close(entered)
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	cfg := everyKindOn()
	cfg.Kinds[sharing.Telemetry] = sharing.Setting{Enabled: true, Endpoint: srv.URL}
	g := sharing.New(cfg, nil)
	p, err := g.Permit(sharing.Telemetry)
	if err != nil {
		t.Fatal(err)
	}
	svc := egress.New(egress.Config{})
	t.Cleanup(svc.CloseIdleConnections)
	c, err := svc.Client(string(sharing.Telemetry), p, egress.Options{})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		resp, err := c.Post(srv.URL, "text/plain", strings.NewReader("batch"))
		if resp != nil {
			_ = resp.Body.Close()
		}
		done <- err
	}()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("the request ended before arriving: %v", err)
	}
	g.SetOff(true)
	select {
	case err := <-done:
		if herr.Kind(err) != egress.ReasonNotPermitted || output.Status(err) != output.Denied {
			t.Fatalf("err = %v: kind %q status %d, want %s (status %d)", err, herr.Kind(err), output.Status(err), egress.ReasonNotPermitted, output.Denied)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the request in flight was not cancelled")
	}
}

// Permits belong to their holder: a released permit, or one whose owner ended,
// leaves the gate without consent changing, so asking repeatedly while the kind
// stays on accumulates nothing.
func TestPermitsAreReleasedByHolderAndOwner(t *testing.T) {
	g := sharing.New(everyKindOn(), nil)
	for range 100 {
		p, err := g.Permit(sharing.Analytics)
		if err != nil {
			t.Fatal(err)
		}
		p.Release()
		p.Release()
		if herr.Kind(context.Cause(p.Context())) != sharing.ReasonReleased {
			t.Fatalf("cause = %v, want %s", context.Cause(p.Context()), sharing.ReasonReleased)
		}
	}
	owner, unload := context.WithCancel(context.Background())
	held := make([]*sharing.Permit, 0, 10)
	for range 10 {
		p, err := g.PermitFor(owner, sharing.Analytics)
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, p)
	}
	if n := g.Live(); n != 10 {
		t.Fatalf("Live() = %d with ten owned permits, want 10", n)
	}
	unload()
	for _, p := range held {
		<-p.Context().Done()
	}
	if n := g.Live(); n != 0 {
		t.Fatalf("Live() = %d after the owner ended, want 0", n)
	}
	if _, err := g.PermitFor(owner, sharing.Analytics); herr.Kind(err) != sharing.ReasonReleased {
		t.Fatalf("an ended owner got a permit: %v", err)
	}
	if p, err := g.Permit(sharing.Analytics); err != nil || p.Context().Err() != nil {
		t.Fatalf("consent is unchanged, yet Permit = %v, %v", p, err)
	}
}

// DH-T-HOST-19, the two gate rows: a permit for an unregistered kind is refused,
// even when the configuration turns that kind on; and every sharing-purpose client
// egress hands out belongs to a listed sender, because egress hands a client only
// for its permit's own kind and the gate issues permits only for table rows. The
// table holds each kind once, so no kind has a second sender row.
//
//dsh:test DH-T-HOST-19
func TestEverySharingClientBelongsToAListedSender(t *testing.T) {
	cfg := everyKindOn()
	for _, k := range []sharing.Kind{"carrier-pigeon", "", "Telemetry", "telemetry "} {
		cfg.Kinds[k] = sharing.Setting{Enabled: true, Endpoint: "https://collector.example/x"}
	}
	g := sharing.New(cfg, nil)
	for _, k := range []sharing.Kind{"carrier-pigeon", "", "Telemetry", "telemetry "} {
		if p, err := g.Permit(k); p != nil || herr.Kind(err) != sharing.ReasonUnregistered {
			t.Errorf("Permit(%q) = %v, %v; want refused with %s", k, p, err, sharing.ReasonUnregistered)
		}
		if _, ok := sharing.Describe(k); ok {
			t.Errorf("Describe(%q) found a row", k)
		}
	}
	if n := len(g.Senders()); n != len(sharing.Kinds()) {
		t.Errorf("Senders() lists %d kinds with unregistered kinds configured, want %d", n, len(sharing.Kinds()))
	}

	listed := map[string]bool{}
	for _, k := range sharing.Kinds() {
		if listed[string(k)] {
			t.Errorf("kind %s has two rows", k)
		}
		listed[string(k)] = true
	}
	svc := egress.New(egress.Config{})
	t.Cleanup(svc.CloseIdleConnections)
	for _, k := range sharing.Kinds() {
		p, err := g.Permit(k)
		if sharing.PerOrigin(k) {
			p, err = g.PermitTo(context.Background(), k, cfg.Kinds[k].Endpoint)
		}
		if err != nil {
			t.Fatalf("Permit(%s): %v", k, err)
		}
		if _, err := svc.Client("carrier-pigeon", p, egress.Options{}); !egress.IsNotPermitted(err) {
			t.Errorf("a %s permit got a client for an unlisted kind: %v", k, err)
		}
		if _, err := svc.Client(string(k), p, egress.Options{Label: string(k)}); err != nil {
			t.Fatalf("Client(%s): %v", k, err)
		}
	}
	handed := svc.Handed()
	if len(handed) != len(sharing.Kinds()) {
		t.Fatalf("Handed() = %d clients, want one per kind (%d)", len(handed), len(sharing.Kinds()))
	}
	for _, c := range handed {
		if !listed[c.Kind] {
			t.Errorf("client %+v belongs to no listed sender", c)
		}
		if info, _ := sharing.Describe(sharing.Kind(c.Kind)); c.Destination != cfg.Kinds[info.Kind].Endpoint {
			t.Errorf("client %+v does not go to its sender's endpoint %q", c, cfg.Kinds[info.Kind].Endpoint)
		}
	}
}

// A sender that asks for its permit while it loads injects ConfiguredKey, so it
// loads after host.sharing has applied the launch's settings, whichever of the two
// is used first. Here the sender is used first: it waits, pending, and is then
// granted the permit the entry's settings allow. Removing the entry unloads the
// sender (releasing its permit) before the gate goes back to every kind off.
func TestConfiguredKeyOrdersALoadTimeSender(t *testing.T) {
	root := testkit.Tree(t)
	g := sharing.New(sharing.Config{}, nil)
	if _, err := sharing.Key.Provide(root, g); err != nil {
		t.Fatal(err)
	}
	asked := make(chan error, 2)
	sender, err := root.Use(cordis.Define("test.sender", func(ctx *cordis.Context, _ cordis.None) error {
		gate, err := sharing.ConfiguredKey.Get(ctx)
		if err != nil {
			return err
		}
		_, err = gate.PermitFor(ctx.Lifetime(), sharing.ModelRequest)
		asked <- err
		return err
	}, cordis.WithInject(sharing.ConfiguredKey.Name())), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := sender.Wait(); err != nil || sender.State() != cordis.Pending {
		t.Fatalf("sender before host.sharing: %v, %v; want pending", sender.State(), err)
	}
	if n := len(asked); n != 0 {
		t.Fatalf("the sender asked %d times before host.sharing configured the gate", n)
	}
	cfg := sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{sharing.ModelRequest: {Enabled: true, Endpoint: "https://model.example"}}}
	entry, err := root.Use(sharing.Component, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := entry.Wait(); err != nil {
		t.Fatal(err)
	}
	if err := sender.Wait(); err != nil || sender.State() != cordis.Active {
		t.Fatalf("sender after host.sharing: %v, %v; want active", sender.State(), err)
	}
	if err := <-asked; err != nil {
		t.Fatalf("the sender's permit was refused: %v", err)
	}
	if n := g.Live(); n != 1 {
		t.Fatalf("live permits = %d, want the sender's 1", n)
	}
	entry.Dispose()
	if err := entry.Wait(); err != nil {
		t.Fatal(err)
	}
	if err := sender.Wait(); err != nil || sender.State() != cordis.Pending {
		t.Fatalf("sender after host.sharing unloaded: %v, %v; want pending", sender.State(), err)
	}
	if n := g.Live(); n != 0 {
		t.Fatalf("live permits = %d after host.sharing unloaded, want 0", n)
	}
}

// TestModelRequestCredentialOrigins: a cloud route's credential origin gets a
// model-request permit only once listed under sharing.kinds.model-request.origins
// (P-60 (b)); the endpoint permit is unchanged, and the origin permit is withdrawn
// when its origin is dropped, the kind turned off or the off-switch set -- but not
// when only the endpoint changes.
func TestModelRequestCredentialOrigins(t *testing.T) {
	const sts = "https://sts.us-east-1.amazonaws.com"
	on := sharing.Setting{Enabled: true, Endpoint: "https://bedrock-runtime.us-east-1.amazonaws.com", Origins: []string{sts}}
	g := sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{sharing.ModelRequest: on}}, nil)
	if _, err := g.PermitTo(context.Background(), sharing.ModelRequest, "https://login.microsoftonline.com"); herr.Kind(err) != sharing.ReasonOriginNotAllowed {
		t.Fatalf("PermitTo(unlisted origin) err = %v, want %s", err, sharing.ReasonOriginNotAllowed)
	}
	ep, err := g.Permit(sharing.ModelRequest)
	if err != nil || ep.Destination() != on.Endpoint {
		t.Fatalf("endpoint permit = %v, %v; want the endpoint", ep.Destination(), err)
	}
	ask := func() *sharing.Permit {
		t.Helper()
		p, err := g.PermitTo(context.Background(), sharing.ModelRequest, sts+"/")
		if err != nil || p.Destination() != sts+"/" || p.DataKind() != sharing.ModelRequest {
			t.Fatalf("PermitTo(listed origin) = %v, %v", p.Destination(), err)
		}
		return p
	}
	p := ask()
	moved := on
	moved.Endpoint = "https://bedrock-runtime.us-west-2.amazonaws.com"
	g.Configure(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{sharing.ModelRequest: moved}})
	if p.Context().Err() != nil || ep.Context().Err() == nil {
		t.Fatalf("an endpoint change: origin permit ended %v, endpoint permit ended %v; want only the endpoint's", p.Context().Err(), ep.Context().Err())
	}
	dropped := moved
	dropped.Origins = nil
	g.Configure(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{sharing.ModelRequest: dropped}})
	if herr.Kind(context.Cause(p.Context())) != sharing.ReasonWithdrawn {
		t.Fatalf("origin dropped: cause = %v, want %s", context.Cause(p.Context()), sharing.ReasonWithdrawn)
	}
	g.Configure(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{sharing.ModelRequest: moved}})
	p = ask()
	g.SetOff(true)
	if p.Context().Err() == nil {
		t.Fatal("the off-switch left the origin permit live")
	}
	if _, err := g.PermitTo(context.Background(), sharing.ModelRequest, sts); herr.Kind(err) != sharing.ReasonOff {
		t.Fatalf("PermitTo under the off-switch err = %v, want %s", err, sharing.ReasonOff)
	}
	g.SetOff(false)
	p = ask()
	g.Configure(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{sharing.ModelRequest: {Origins: []string{sts}}}})
	if p.Context().Err() == nil {
		t.Fatal("model-request turned off left the origin permit live")
	}
	if _, err := g.PermitTo(context.Background(), sharing.ModelRequest, sts); herr.Kind(err) != sharing.ReasonDisabled {
		t.Fatalf("PermitTo with model-request off err = %v, want %s", err, sharing.ReasonDisabled)
	}
}
