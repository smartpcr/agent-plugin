package builtin

import (
	"slices"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/telemetry/otlplog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/feedback"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
)

// C140/C141: host.otlplog and human.feedback are in the release catalogue;
// host.otlplog is on the optional list (no shipped layer mounts it, so telemetry
// is off by default), human.feedback is not, since the web layer mounts it under
// the answer-feedback control (DH-D-UICHAT-8, recording only); and a layer
// naming them composes: each provides its service with no request sent, and
// unloading them withdraws both services.
func TestOTLPExporterAndFeedbackLoadFromTheReleaseCatalogue(t *testing.T) {
	release, err := Catalog()
	if err != nil {
		t.Fatal(err)
	}
	names := []string{otlplog.Name, feedback.Name}
	var items []catalog.Item
	for _, it := range release.Items() {
		if slices.Contains(names, it.Name) {
			items = append(items, it)
		}
	}
	if len(items) != len(names) {
		t.Fatalf("release catalogue has %d of %v", len(items), names)
	}
	optional, err := profile.Optional()
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		listed := slices.ContainsFunc(optional, func(o profile.OptionalItem) bool { return o.Name == n })
		if want := n == otlplog.Name; listed != want {
			t.Errorf("%s on the optional list: %v, want %v", n, listed, want)
		}
	}

	cat, err := catalog.Build(items)
	if err != nil {
		t.Fatal(err)
	}
	rec := egresstest.New(t)
	root := testkit.Tree(t)
	if _, err := egress.Key.Provide(root, rec.Service()); err != nil {
		t.Fatal(err)
	}
	reg := views.New()
	if _, err := views.Key.Provide(root, reg); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Key.Provide(root, session.NewService(root, memstore.New(), session.Config{Folder: reg})); err != nil {
		t.Fatal(err)
	}
	f, err := root.Use(loader.Component, loader.Options{Resolver: cat})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Wait(); err != nil {
		t.Fatal(err)
	}
	ldr, err := loader.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := ldr.Apply([]loader.EntryOptions{{ID: "otlp", Name: otlplog.Name}, {ID: "feedback", Name: feedback.Name}}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"otlp", "feedback"} {
		e := ldr.Find(id)
		if e == nil {
			t.Fatalf("no entry %s", id)
		}
		fb := ldr.Fiber(e)
		if err := fb.Wait(); err != nil || fb.State() != cordis.Active {
			t.Fatalf("%s is %s (%v), want active", id, fb.State(), err)
		}
	}
	if _, ok := otlplog.Key.Lookup(root); !ok {
		t.Error("host.otlplog provides no exporter service")
	}
	if _, ok := feedback.Key.Lookup(root); !ok {
		t.Error("human.feedback provides no feedback service")
	}
	if got := rec.Requests(); len(got) != 0 {
		t.Errorf("mounting the exporter and feedback sent %d requests: %+v", len(got), got)
	}

	if err := ldr.Apply(nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := otlplog.Key.Lookup(root); ok {
		t.Error("the exporter service outlives its unloaded entry")
	}
	if _, ok := feedback.Key.Lookup(root); ok {
		t.Error("the feedback service outlives its unloaded entry")
	}
}
