package identity_test

import (
	"context"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/identity"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

var bg = context.Background()

var uuid4 = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

type gate struct {
	off bool
	on  map[identity.Purpose]bool
}

func (g gate) Off() bool                       { return g.off }
func (g gate) Enabled(p identity.Purpose) bool { return g.on[p] }

func openDB(t *testing.T, path string) *sqlite.Store {
	t.Helper()
	s, err := sqlite.Open(bg, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(bg) })
	return s
}

func open(t *testing.T, db *sqlite.Store, g identity.Gate) *identity.Service {
	t.Helper()
	s, err := identity.Open(bg, db, identity.Options{Gate: g})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

var telemetryOn = gate{on: map[identity.Purpose]bool{identity.PurposeTelemetry: true}}

// DH-T-HUMAN-16: Current on a fresh home reports none and creates nothing;
// Ensure fails for a purpose that is off or under the off-switch; two concurrent
// Ensure calls on one database return one value; Reset is seen by a second
// store instance.
//
//dsh:test DH-T-HUMAN-16
func TestIdentityIsCreatedOnlyWhenOptedIn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dsh.db")
	db := openDB(t, path)

	fresh := open(t, db, gate{})
	if id, ok, err := fresh.Current(bg); err != nil || ok || id != "" {
		t.Fatalf("Current on a fresh home = %q, %v, %v", id, ok, err)
	}
	for _, g := range []identity.Gate{
		gate{},
		gate{on: map[identity.Purpose]bool{identity.PurposeSessionUpload: true}},
		gate{off: true, on: map[identity.Purpose]bool{identity.PurposeTelemetry: true}},
		nil,
	} {
		s := open(t, db, g)
		if _, err := s.Ensure(bg, identity.PurposeTelemetry); !herr.Has(err, identity.ReasonNotEnabled) {
			t.Errorf("Ensure under %+v = %v, want %s", g, err, identity.ReasonNotEnabled)
		}
	}
	if _, ok, _ := fresh.Current(bg); ok {
		t.Fatal("a refused Ensure created the identifier")
	}

	// Two instances (two processes) ensure at once: one value.
	a, b := open(t, db, telemetryOn), open(t, openDB(t, path), telemetryOn)
	var wg sync.WaitGroup
	ids := make([]string, 8)
	for i := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s := a
			if i%2 == 1 {
				s = b
			}
			id, err := s.Ensure(bg, identity.PurposeTelemetry)
			if err != nil {
				t.Errorf("Ensure: %v", err)
			}
			ids[i] = id
		}()
	}
	wg.Wait()
	for _, id := range ids {
		if id != ids[0] || !uuid4.MatchString(id) {
			t.Fatalf("concurrent Ensure returned %q", ids)
		}
	}
	if id, ok, err := fresh.Current(bg); err != nil || !ok || id != ids[0] {
		t.Fatalf("Current after Ensure = %q, %v, %v", id, ok, err)
	}

	// Reset by one instance is seen by the other; the next Ensure mints anew.
	if err := a.Reset(bg); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := b.Current(bg); err != nil || ok {
		t.Fatalf("Current on a second instance after Reset = %v, %v", ok, err)
	}
	if id, err := b.Ensure(bg, identity.PurposeTelemetry); err != nil || id == ids[0] {
		t.Fatalf("Ensure after Reset = %q, %v; want a new identifier", id, err)
	}
}

func TestEnsureReportsAFailedMint(t *testing.T) {
	db := openDB(t, filepath.Join(t.TempDir(), "dsh.db"))
	s, err := identity.Open(bg, db, identity.Options{Gate: telemetryOn, Rand: strings.NewReader("short")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Ensure(bg, identity.PurposeTelemetry); err == nil {
		t.Fatal("a mint without randomness succeeded")
	}
	if _, ok, _ := s.Current(bg); ok {
		t.Fatal("a failed mint stored an identifier")
	}
}

// The sharing gate's off-switch and kinds decide the purposes; the route's
// Installation switch decides its own.
func TestSharingGate(t *testing.T) {
	none := func(string) (string, bool) { return "", false }
	g := sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{
		sharing.Telemetry: {Enabled: true, Endpoint: "https://collector.invalid"},
	}}, none)
	installed := false
	ig := identity.SharingGate(g, func() bool { return installed })
	if ig.Off() || !ig.Enabled(identity.PurposeTelemetry) || ig.Enabled(identity.PurposeSessionUpload) || ig.Enabled(identity.PurposeAnalytics) {
		t.Fatal("telemetry on, session upload and analytics off is not what the gate reports")
	}
	analytics := sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{
		sharing.Analytics: {Enabled: true, Endpoint: "https://collector.invalid"},
	}}, none)
	if ag := identity.SharingGate(analytics, nil); !ag.Enabled(identity.PurposeAnalytics) || ag.Enabled(identity.PurposeTelemetry) {
		t.Fatal("analytics on, telemetry off is not what the gate reports")
	}
	if ig.Enabled(identity.PurposeInstallation) || identity.SharingGate(g, nil).Enabled(identity.PurposeInstallation) {
		t.Fatal("the Installation purpose is on while its switch is off")
	}
	installed = true
	if !ig.Enabled(identity.PurposeInstallation) || ig.Enabled("other") {
		t.Fatal("the Installation switch or an unknown purpose is misreported")
	}
	g.SetOff(true)
	if !ig.Off() || ig.Enabled(identity.PurposeTelemetry) {
		t.Fatal("the off-switch is not reported")
	}
}
