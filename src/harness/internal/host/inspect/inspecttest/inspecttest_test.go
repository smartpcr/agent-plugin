package inspecttest_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/inspect"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/inspect/inspecttest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/inventory"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
)

// fakeInspector answers every query with its request, or fails the one named
// by fail.
type fakeInspector struct {
	dir   []inspect.ProviderInfo
	fail  string
	asked []inspect.Request
}

func (f *fakeInspector) Directory() []inspect.ProviderInfo { return f.dir }

func (f *fakeInspector) Query(r inspect.Request) (json.RawMessage, error) {
	f.asked = append(f.asked, r)
	if r.Provider+"."+r.Method == f.fail {
		return nil, errors.New("no answer")
	}
	return json.Marshal(r.Provider + "." + r.Method)
}

func TestSourcesAreTheFixedComposition(t *testing.T) {
	var writes atomic.Int32
	src, err := inspecttest.Sources(&writes)
	if err != nil {
		t.Fatal(err)
	}
	if src.Platform != "linux/amd64" {
		t.Fatalf("platform %q", src.Platform)
	}
	inv, ok := src.Inventory()
	if !ok || len(inv.List()) != 5 || inv.Plugins().Available {
		t.Fatalf("inventory %v %+v", ok, inv)
	}
	reg, ok := src.Tools()
	if !ok || len(reg.Catalogue()) != 2 {
		t.Fatalf("tools %v", ok)
	}
	evs := src.Events()
	if len(evs) != 2 || evs[0].Name != "message/user" || evs[1].Name != "plugin-host/detached" || evs[1].Schema == nil {
		t.Fatalf("events %+v", evs)
	}
	h, ok := src.Host()
	if !ok || h.Version != "0.5.0" || h.Config == nil {
		t.Fatalf("host %v %+v", ok, h)
	}
	svc, ok := src.Plugins()
	if !ok {
		t.Fatal("no plugin host")
	}
	ps := svc.Plugins()
	if len(ps) != 2 || ps[0].ID != "alpha" || ps[1].ID != "beta" || ps[1].Status.State != plugin.StateFailed {
		t.Fatalf("plugins %+v", ps)
	}
	if writes.Load() != 0 {
		t.Fatalf("listing wrote %d times", writes.Load())
	}
}

// The plugin host refuses every write and counts each.
func TestPluginHostCountsAndRefusesWrites(t *testing.T) {
	var writes atomic.Int32
	h := inspecttest.PluginHost{Writes: &writes}
	if e, err := h.Run(nil, plugin.Entry{}); err == nil || e != nil {
		t.Fatalf("run %v %v", e, err)
	}
	if err := h.Restart(context.Background(), "alpha"); err == nil {
		t.Fatal("restart succeeded")
	}
	if n := writes.Load(); n != 2 {
		t.Fatalf("writes %d, want 2", n)
	}
}

// Attach and Detach are writes too: each is refused and counted, and Attach
// returns no descriptor.
func TestPluginHostRefusesAttachAndDetach(t *testing.T) {
	var writes atomic.Int32
	h := inspecttest.PluginHost{Writes: &writes}
	if d, err := h.Attach(context.Background(), plugin.AttachRequest{}); err == nil || d.ID != "" {
		t.Fatalf("attach %+v %v", d, err)
	}
	if err := h.Detach(context.Background(), agent.Ref{}, "beta"); err == nil {
		t.Fatal("detach succeeded")
	}
	if n := writes.Load(); n != 2 {
		t.Fatalf("writes %d, want 2", n)
	}
}

func TestHostConfigCatalogue(t *testing.T) {
	for _, tc := range []struct {
		name   string
		ok     bool
		hasTyp bool
	}{
		{"host.web", true, true},
		{inventory.Name, true, false},
		{"plugin.entry", true, false},
		{"host.unknown", false, false},
	} {
		typ, ok := inspecttest.HostConfig(tc.name)
		if ok != tc.ok || (typ != nil) != tc.hasTyp {
			t.Errorf("%s: %v %v", tc.name, typ, ok)
		}
		if tc.hasTyp && typ.Kind() != reflect.Struct {
			t.Errorf("%s: kind %v", tc.name, typ.Kind())
		}
	}
}

// Render queries every method once with its input, Entries.list a second time
// with its page, and fails on the first query that fails.
func TestRenderQueriesEveryMethod(t *testing.T) {
	f := &fakeInspector{dir: []inspect.ProviderInfo{
		{Name: "Entries", Methods: []inspect.MethodInfo{{Name: "list"}}},
		{Name: "Tools", Methods: []inspect.MethodInfo{{Name: "schema"}, {Name: "list"}}},
	}}
	out, err := inspecttest.Render(f)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != 5 || !strings.HasPrefix(lines[0], "directory -> [") {
		t.Fatalf("render %q", out)
	}
	want := []string{
		`Entries.list  -> "Entries.list"`,
		`Entries.list {"offset":3,"limit":2} -> "Entries.list"`,
		`Tools.schema {"name":"read_file"} -> "Tools.schema"`,
		`Tools.list  -> "Tools.list"`,
	}
	for i, w := range want {
		if lines[i+1] != w {
			t.Errorf("line %d %q, want %q", i+1, lines[i+1], w)
		}
	}
	if len(f.asked) != 4 || string(f.asked[1].Input) != inspecttest.Inputs["Entries.list#2"] {
		t.Fatalf("asked %+v", f.asked)
	}

	f = &fakeInspector{dir: f.dir, fail: "Tools.schema"}
	if out, err := inspecttest.Render(f); err == nil || out != "" || !strings.Contains(err.Error(), "Tools.schema") {
		t.Fatalf("a failing query rendered %q, %v", out, err)
	}
}
