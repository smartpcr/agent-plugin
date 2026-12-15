package plugins_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/plugins"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubplugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/fsx"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	pluginhost "github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/host"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/manifest"
)

const helloManifest = `{
  "manifest": 1, "name": "hello", "version": "1.0.0", "title": "Hello",
  "protocol": "plugin", "protocolVersions": [1],
  "run": {"command": "./bin/hello"},
  "capabilities": [
    {"name": "tools.offer", "reason": "offers greet"},
    {"name": "tools.call", "parameters": {"tools": ["read_file"]}}
  ]
}`

// host is the real Local host with a failing copy on demand.
type host struct {
	plugins.Local
	approveErr error
	approved   int
}

func (h *host) Approve(dir, digest string) error {
	if h.approveErr != nil {
		return h.approveErr
	}
	h.approved++
	return h.Local.Approve(dir, digest)
}

// failing fails every Apply after delegating nothing.
type failing struct{ *config.Service }

func (failing) Apply(context.Context, config.Edit) (string, error) {
	return "", errors.New("apply failed")
}

func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(b)
}

func reason(t *testing.T, err error, want herr.Reason) {
	t.Helper()
	if !herr.Has(err, want) {
		t.Fatalf("err = %v, want %s", err, want)
	}
}

// TestManagerChangesOneEntryPerCall is DH-T-BOOT-20: every inspection problem,
// a moved digest and a grant the manifest does not request refuse Add with no
// copy and no write; a failure after the copy writes no entry; Add writes one
// insert holding the digest and the granted subset; a protected entry is
// refused; Remove leaves the operator's directory byte-identical and takes the
// approved copy only with purge; every call raises plugins.Operation start and
// end, with no path in it.
//
//dsh:test DH-T-BOOT-20
func TestManagerChangesOneEntryPerCall(t *testing.T) {
	ctx := context.Background()
	root := temphome.Dir(t)
	def := profile.Definition{Name: "probe"}
	layer := profile.LayerPath(root, def.Name)
	temphome.Write(t, layer, "# mine\n- insert:\n    - id: keep\n      name: x.probe\n")
	cs, err := config.NewService(config.ServiceOptions{Stack: func(r config.ReadFile) ([]loader.Layer, []loader.Issue, error) {
		return profile.Stack(def, profile.Sources{Home: root, Read: profile.ReadFile(r)})
	}})
	if err != nil {
		t.Fatal(err)
	}
	h := &host{Local: plugins.Local{Home: root}}
	var ops []plugins.Operation
	m := plugins.New(cs, h, plugins.Options{Required: []string{"keep"}, OnOperation: func(o plugins.Operation) { ops = append(ops, o) }})

	src := writeTree(t, map[string]string{plugin.ManifestFile: helloManifest, "bin/hello": "#!/bin/sh\n"})
	before := read(t, filepath.Join(src, plugin.ManifestFile))
	rep, _ := m.Inspect(ctx, src)
	if !rep.OK() {
		t.Fatalf("inspect: %v", rep.Err())
	}
	offer := []plugin.Capability{{Name: "tools.offer"}}
	copies := filepath.Join(root, "plugins", "hello")
	untouched := func(step string) {
		t.Helper()
		if _, err := os.Stat(copies); !os.IsNotExist(err) {
			t.Fatalf("%s: a copy was made", step)
		}
		if got := read(t, layer); got != "# mine\n- insert:\n    - id: keep\n      name: x.probe\n" {
			t.Fatalf("%s: layer written:\n%s", step, got)
		}
	}

	bad := writeTree(t, map[string]string{"bin/hello": "x"})
	_, err = m.Add(ctx, bad, rep.Digest, offer, plugins.AddOptions{})
	reason(t, err, plugins.ReasonInvalid)
	untouched("no manifest")
	_, err = m.Add(ctx, src, "sha256:"+strings.Repeat("0", 64), offer, plugins.AddOptions{})
	reason(t, err, plugins.ReasonInvalid)
	untouched("moved digest")
	_, err = m.Add(ctx, src, rep.Digest, []plugin.Capability{{Name: "session.events.read", Parameters: &plugin.Parameters{Types: []string{"message"}}}}, plugins.AddOptions{})
	reason(t, err, plugins.ReasonInvalid)
	untouched("grant not requested")
	h.approveErr = errors.New("disk full")
	if _, err = m.Add(ctx, src, rep.Digest, offer, plugins.AddOptions{}); err == nil {
		t.Fatal("a failed copy added the plugin")
	}
	untouched("failed copy")
	h.approveErr = nil

	if _, err := plugins.New(failing{cs}, h, plugins.Options{}).Add(ctx, src, rep.Digest, offer, plugins.AddOptions{}); err == nil {
		t.Fatal("a failed apply reported success")
	}
	if _, err := os.Stat(manifest.CodeDir(filepath.Join(copies, "code"), rep.Digest)); err != nil {
		t.Fatalf("the copy made before the failed write: %v", err)
	}
	if !strings.Contains(read(t, layer), "id: keep") || strings.Contains(read(t, layer), "plugin.entry") {
		t.Fatalf("a failed apply wrote an entry:\n%s", read(t, layer))
	}

	if _, err := m.Add(ctx, src, rep.Digest, offer, plugins.AddOptions{}); err != nil {
		t.Fatal(err)
	}
	text := read(t, layer)
	if strings.Count(text, "insert:") != 2 || !strings.Contains(text, rep.Digest) || !strings.Contains(text, "tools.offer") || strings.Contains(text, "tools.call") {
		t.Fatalf("layer after add:\n%s", text)
	}
	_, err = m.Add(ctx, src, rep.Digest, offer, plugins.AddOptions{})
	reason(t, err, plugins.ReasonExists)

	list, _ := m.List(ctx)
	ids := []string{}
	for _, i := range list {
		ids = append(ids, i.ID)
		if i.ID == "plugins:hello" && (i.Name != plugins.EntryName || i.Layer == "" || i.Protected) {
			t.Fatalf("listed %+v", i)
		}
		if i.ID == "keep" && !i.Protected {
			t.Fatalf("required entry not protected: %+v", i)
		}
	}
	if !slices.Contains(ids, "plugins:hello") || !slices.Contains(ids, "keep") {
		t.Fatalf("listed %v", ids)
	}

	if _, err := m.SetEnabled(ctx, "plugins:hello", false); err != nil {
		t.Fatal(err)
	}
	if list, _ = m.List(ctx); !slices.ContainsFunc(list, func(i plugins.Info) bool { return i.ID == "plugins:hello" && i.Disabled }) {
		t.Fatalf("not disabled: %+v", list)
	}
	_, err = m.SetEnabled(ctx, "keep", false)
	reason(t, err, plugins.ReasonProtected)
	_, err = m.Remove(ctx, "keep", false)
	reason(t, err, plugins.ReasonProtected)
	_, err = m.Remove(ctx, "nope", false)
	reason(t, err, plugins.ReasonNotFound)

	if _, err := m.Remove(ctx, "plugins:hello", false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(copies); err != nil {
		t.Fatal("remove without purge took the copy")
	}
	if _, err := m.Add(ctx, src, rep.Digest, offer, plugins.AddOptions{}); err != nil {
		t.Fatalf("add after remove: %v", err)
	}
	if _, err := m.Remove(ctx, "plugins:hello", true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(copies); !os.IsNotExist(err) {
		t.Fatal("purge left the copy")
	}
	if read(t, filepath.Join(src, plugin.ManifestFile)) != before {
		t.Fatal("the operator's directory changed")
	}
	if list, _ = m.List(ctx); slices.ContainsFunc(list, func(i plugins.Info) bool { return i.ID == "plugins:hello" }) {
		t.Fatal("removed entry still listed")
	}

	if err := m.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if len(ops) != 2*13 {
		t.Fatalf("%d notices: %+v", len(ops), ops)
	}
	for i, o := range ops {
		phase := []string{"start", "end"}[i%2]
		if o.Phase != phase || o.ID != ops[i-i%2].ID || strings.Contains(o.Target+o.Outcome, root) {
			t.Fatalf("notice %d = %+v", i, o)
		}
	}
	if last := ops[len(ops)-1]; last.Action != "remove" || last.Outcome != "done" {
		t.Fatalf("last notice %+v", last)
	}
}

func service(t *testing.T, text string) (*config.Service, string) {
	t.Helper()
	root := temphome.Dir(t)
	def := profile.Definition{Name: "probe"}
	layer := profile.LayerPath(root, def.Name)
	temphome.Write(t, layer, text)
	cs, err := config.NewService(config.ServiceOptions{Stack: func(r config.ReadFile) ([]loader.Layer, []loader.Issue, error) {
		return profile.Stack(def, profile.Sources{Home: root, Read: profile.ReadFile(r)})
	}})
	if err != nil {
		t.Fatal(err)
	}
	return cs, layer
}

// TestManagerGuardsProtectedDescendants: disabling or removing a group refuses
// when a management entry or a required id sits anywhere below it, and the
// layer is not written.
func TestManagerGuardsProtectedDescendants(t *testing.T) {
	ctx := context.Background()
	text := "- insert:\n" +
		"    - id: ops\n      group: true\n      children:\n" +
		"        - id: inner\n          group: true\n          children:\n" +
		"            - id: host\n              name: plugin.host\n" +
		"    - id: kit\n      group: true\n      children:\n" +
		"        - id: keep\n          name: x.probe\n" +
		"    - id: free\n      group: true\n      children:\n" +
		"        - id: leaf\n          name: x.probe\n"
	cs, layer := service(t, text)
	m := plugins.New(cs, &host{Local: plugins.Local{Home: t.TempDir()}}, plugins.Options{Required: []string{"kit:keep"}})
	defer m.Close(ctx)
	for _, id := range []string{"ops", "ops:inner", "ops:inner:host", "kit"} {
		_, err := m.SetEnabled(ctx, id, false)
		reason(t, err, plugins.ReasonProtected)
		_, err = m.Remove(ctx, id, true)
		reason(t, err, plugins.ReasonProtected)
	}
	if got := read(t, layer); got != text {
		t.Fatalf("a refused change wrote the layer:\n%s", got)
	}
	if _, err := m.SetEnabled(ctx, "ops", true); err != nil {
		t.Fatalf("enabling a group holding a management entry: %v", err)
	}
	if _, err := m.SetEnabled(ctx, "free", false); err != nil {
		t.Fatalf("disabling an unprotected group: %v", err)
	}
}

// TestManagerNoticesNeverBlockOperations: a listener stalled past any queue
// bound delays no operation, Close reports the undelivered notices when its
// context ends, and once the listener resumes every notice arrives in order.
func TestManagerNoticesNeverBlockOperations(t *testing.T) {
	ctx := context.Background()
	cs, _ := service(t, "- insert:\n    - id: keep\n      name: x.probe\n")
	release := make(chan struct{})
	var ops []plugins.Operation
	m := plugins.New(cs, &host{Local: plugins.Local{Home: t.TempDir()}}, plugins.Options{OnOperation: func(o plugins.Operation) {
		<-release
		ops = append(ops, o)
	}})
	const n = 200
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		for range n {
			_, _ = m.Remove(ctx, "nope", false)
		}
	}()
	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("operations blocked behind a stalled listener")
	}
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if err := m.Close(short); err == nil {
		t.Fatal("Close reported delivery while the listener is stalled")
	}
	_, err := m.Remove(ctx, "nope", false)
	reason(t, err, plugins.ReasonClosed)
	close(release)
	if err := m.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if len(ops) != 2*n {
		t.Fatalf("%d notices, want %d", len(ops), 2*n)
	}
	for i, o := range ops {
		if o.ID != i/2+1 || o.Phase != []string{"start", "end"}[i%2] {
			t.Fatalf("notice %d = %+v", i, o)
		}
	}
}

// installedHello sets up a manager over a fresh home whose profile layer has
// plugins:hello installed from src with tools.offer granted.
func installedHello(t *testing.T) (m *plugins.Manager, cs *config.Service, root, layer, src, digest string) {
	t.Helper()
	ctx := context.Background()
	root = temphome.Dir(t)
	def := profile.Definition{Name: "probe"}
	layer = profile.LayerPath(root, def.Name)
	temphome.Write(t, layer, "- insert:\n    - id: keep\n      name: x.probe\n")
	cs, err := config.NewService(config.ServiceOptions{Stack: func(r config.ReadFile) ([]loader.Layer, []loader.Issue, error) {
		return profile.Stack(def, profile.Sources{Home: root, Read: profile.ReadFile(r)})
	}})
	if err != nil {
		t.Fatal(err)
	}
	m = plugins.New(cs, &host{Local: plugins.Local{Home: root}}, plugins.Options{})
	t.Cleanup(func() { _ = m.Close(ctx) })
	src = writeTree(t, map[string]string{plugin.ManifestFile: helloManifest, "bin/hello": "#!/bin/sh\n"})
	rep, _ := m.Inspect(ctx, src)
	if _, err := m.Add(ctx, src, rep.Digest, []plugin.Capability{{Name: "tools.offer"}}, plugins.AddOptions{}); err != nil {
		t.Fatal(err)
	}
	return m, cs, root, layer, src, rep.Digest
}

// record is the composed grant record of plugins:hello.
func record(t *testing.T, cs *config.Service) plugin.Entry {
	t.Helper()
	for _, g := range cs.Desired().Report.Tree {
		for _, e := range g.Children {
			if g.ID == plugins.Group && e.ID == "hello" {
				var rec plugin.Entry
				if err := json.Unmarshal(e.Config, &rec); err != nil {
					t.Fatal(err)
				}
				return rec
			}
		}
	}
	t.Fatal("plugins:hello is not in the tree")
	return plugin.Entry{}
}

// TestManagerGrantsRevokesAndReplaces: grant widens the record only within the
// manifest at the approved digest, revoke narrows it, and a grant at the
// digest of a replaced directory is the replacement approval: a new approved
// copy and a record bound to the new digest and version. Every refusal leaves
// the layer as it was.
func TestManagerGrantsRevokesAndReplaces(t *testing.T) {
	ctx := context.Background()
	m, cs, root, layer, src, digest := installedHello(t)
	call := plugin.Capability{Name: "tools.call", Parameters: &plugin.Parameters{Tools: []string{"read_file"}}}
	if _, err := m.Grant(ctx, "plugins:hello", digest, []plugin.Capability{call}); err != nil {
		t.Fatal(err)
	}
	if rec := record(t, cs); len(rec.Grants) != 2 || rec.Grants[1].Name != "tools.call" || rec.Digest != digest {
		t.Fatalf("record after grant: %+v", rec)
	}
	before := read(t, layer)
	_, err := m.Grant(ctx, "plugins:hello", digest, []plugin.Capability{{Name: "session.events.read", Parameters: &plugin.Parameters{Types: []string{"message"}}}})
	reason(t, err, plugins.ReasonInvalid)
	_, err = m.Grant(ctx, "keep", digest, nil)
	reason(t, err, plugins.ReasonInvalid)
	if read(t, layer) != before {
		t.Fatal("a refused grant wrote the layer")
	}

	if _, err := m.Revoke(ctx, "plugins:hello", []string{"tools.call"}); err != nil {
		t.Fatal(err)
	}
	if rec := record(t, cs); len(rec.Grants) != 1 || rec.Grants[0].Name != "tools.offer" {
		t.Fatalf("record after revoke: %+v", rec)
	}
	before = read(t, layer)
	_, err = m.Revoke(ctx, "plugins:hello", []string{"tools.call"})
	reason(t, err, plugins.ReasonInvalid)

	temphome.Write(t, filepath.Join(src, plugin.ManifestFile), strings.Replace(helloManifest, `"1.0.0"`, `"1.1.0"`, 1))
	next, _ := m.Inspect(ctx, src)
	if !next.OK() || next.Digest == digest {
		t.Fatalf("replaced directory: %v %s", next.Err(), next.Digest)
	}
	_, err = m.Grant(ctx, "plugins:hello", "sha256:"+strings.Repeat("0", 64), nil)
	reason(t, err, plugins.ReasonInvalid)
	if read(t, layer) != before {
		t.Fatal("a refused replacement wrote the layer")
	}
	if _, err := m.Grant(ctx, "plugins:hello", next.Digest, nil); err != nil {
		t.Fatal(err)
	}
	if rec := record(t, cs); rec.Digest != next.Digest || rec.Version != "1.1.0" || len(rec.Grants) != 1 || rec.Grants[0].Name != "tools.offer" {
		t.Fatalf("record after replacement: %+v", rec)
	}
	if _, err := os.Stat(manifest.CodeDir(filepath.Join(root, "plugins", "hello", "code"), next.Digest)); err != nil {
		t.Fatalf("no approved copy of the replacement: %v", err)
	}
}

// TestManagerGrantWidensOneParameterizedGrant: a record granting tools.call for
// read_file, from a manifest requesting read_file and write_file, widens to
// one tools.call grant for both -- by a bare name or by the missing tool --
// never a second tools.call the record's validation would refuse.
func TestManagerGrantWidensOneParameterizedGrant(t *testing.T) {
	ctx := context.Background()
	m, cs, _, _, src, _ := installedHello(t)
	temphome.Write(t, filepath.Join(src, plugin.ManifestFile), strings.Replace(helloManifest, `["read_file"]`, `["read_file", "write_file"]`, 1))
	next, _ := m.Inspect(ctx, src)
	narrow := plugin.Capability{Name: "tools.call", Parameters: &plugin.Parameters{Tools: []string{"read_file"}}}
	if _, err := m.Grant(ctx, "plugins:hello", next.Digest, []plugin.Capability{narrow}); err != nil {
		t.Fatal(err)
	}
	calls := func() []plugin.Capability {
		return slices.DeleteFunc(record(t, cs).Grants, func(c plugin.Capability) bool { return c.Name != "tools.call" })
	}
	for _, g := range []plugin.Capability{
		{Name: "tools.call", Parameters: &plugin.Parameters{Tools: []string{"write_file"}}},
		{Name: "tools.call"},
		narrow,
	} {
		if _, err := m.Grant(ctx, "plugins:hello", next.Digest, []plugin.Capability{g}); err != nil {
			t.Fatalf("grant %+v: %v", g, err)
		}
		if got := calls(); len(got) != 1 || !slices.Equal(got[0].Parameters.Tools, []string{"read_file", "write_file"}) {
			t.Fatalf("after grant %+v the record's tools.call grants are %+v", g, got)
		}
	}
	_, err := m.Grant(ctx, "plugins:hello", next.Digest, []plugin.Capability{{Name: "tools.call", Parameters: &plugin.Parameters{Tools: []string{"delete_file"}}}})
	reason(t, err, plugins.ReasonInvalid)
}

// TestManagerPurgeRetriesAfterABusyOwner: remove --purge while a host owns the
// plugin removes the entry but keeps the copy; Purge then finishes the cleanup
// once the owner lets go, and refuses while the plugin is installed.
func TestManagerPurgeRetriesAfterABusyOwner(t *testing.T) {
	ctx := context.Background()
	m, _, root, _, src, digest := installedHello(t)
	copies := filepath.Join(root, "plugins", "hello")
	_, err := m.Purge(ctx, "hello")
	reason(t, err, plugins.ReasonExists)

	owner, err := fsx.TryLock(pluginhost.LockPath(root, "hello"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = m.Remove(ctx, "plugins:hello", true)
	reason(t, err, plugins.ReasonInUse)
	if list, _ := m.List(ctx); slices.ContainsFunc(list, func(i plugins.Info) bool { return i.ID == "plugins:hello" }) {
		t.Fatal("the entry stayed")
	}
	_, err = m.Purge(ctx, "hello")
	reason(t, err, plugins.ReasonInUse)
	if _, err := os.Stat(copies); err != nil {
		t.Fatalf("a refused purge took the copy: %v", err)
	}
	if err := owner.Unlock(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Purge(ctx, "hello"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(copies); !os.IsNotExist(err) {
		t.Fatalf("purge retry left the copy: %v", err)
	}
	if _, err := m.Add(ctx, src, digest, []plugin.Capability{{Name: "tools.offer"}}, plugins.AddOptions{}); err != nil {
		t.Fatalf("add after the cleanup: %v", err)
	}
}

// TestManagerAddMountsTheToolBesideAPreconfiguredHost: a profile that mounts
// plugin.host itself, with no boot.plugins.tool, gets plugin_manager beside
// that host on the first installation, keeps its own host entry (no second
// one), and a profile already holding both gets neither again.
func TestManagerAddMountsTheToolBesideAPreconfiguredHost(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct{ name, text, tool string }{
		{"top level", "- insert:\n    - id: own-host\n      name: plugin.host\n", "boot.plugins.tool"},
		{"in the group", "- insert:\n    - id: plugins\n      group: true\n      children:\n        - id: own-host\n          name: plugin.host\n", "plugins:boot.plugins.tool"},
		{"both", "- insert:\n    - id: own-host\n      name: plugin.host\n    - id: own-tool\n      name: boot.plugins.tool\n", "own-tool"},
	} {
		t.Run(c.name, func(t *testing.T) {
			cs, _ := service(t, c.text)
			m := plugins.New(cs, &host{Local: plugins.Local{Home: t.TempDir()}}, plugins.Options{})
			defer m.Close(ctx)
			src := writeTree(t, map[string]string{plugin.ManifestFile: helloManifest, "bin/hello": "#!/bin/sh\n"})
			rep, _ := m.Inspect(ctx, src)
			if _, err := m.Add(ctx, src, rep.Digest, []plugin.Capability{{Name: "tools.offer"}}, plugins.AddOptions{}); err != nil {
				t.Fatal(err)
			}
			list, _ := m.List(ctx)
			count := map[string][]string{}
			for _, info := range list {
				count[info.Name] = append(count[info.Name], info.ID)
			}
			if got := count[plugins.HostName]; len(got) != 1 || !strings.HasSuffix(got[0], "own-host") {
				t.Fatalf("plugin.host entries %v, want only the profile's own", got)
			}
			if got := count[plugins.ToolComponent]; !slices.Equal(got, []string{c.tool}) {
				t.Fatalf("boot.plugins.tool entries %v, want [%s]", got, c.tool)
			}
			if got := count[plugins.EntryName]; !slices.Equal(got, []string{"plugins:hello"}) {
				t.Fatalf("plugin entries %v", got)
			}
		})
	}
}

// TestManagerFirstInstallJoinsTheBasePluginGroup (P-25): on a base-stacked
// profile, whose base layer mounts plugins/plugin.host, the first installation
// of testkit/stubplugin writes one insert into that group holding only
// boot.plugins.tool and the plugin's entry; composition reports no issue (no
// "already exists"), and the tree still holds exactly one plugin.host, base's.
func TestManagerFirstInstallJoinsTheBasePluginGroup(t *testing.T) {
	ctx := context.Background()
	root := temphome.Dir(t)
	def, err := profile.Lookup(profile.Web)
	if err != nil {
		t.Fatal(err)
	}
	cs, err := config.NewService(config.ServiceOptions{Stack: func(r config.ReadFile) ([]loader.Layer, []loader.Issue, error) {
		return profile.Stack(def, profile.Sources{Home: root, Read: profile.ReadFile(r)})
	}})
	if err != nil {
		t.Fatal(err)
	}
	m := plugins.New(cs, &host{Local: plugins.Local{Home: root}}, plugins.Options{})
	defer m.Close(ctx)

	src := t.TempDir()
	bin := stubplugin.Build(t)
	name := "stub-plugin" + filepath.Ext(bin)
	b, err := os.ReadFile(bin)
	if err == nil {
		err = os.WriteFile(filepath.Join(src, name), b, 0o755)
	}
	if err != nil {
		t.Fatal(err)
	}
	offer := []plugin.Capability{{Name: plugin.CapToolsOffer}}
	raw, err := json.Marshal(plugin.Manifest{Format: plugin.ManifestFormat, Name: "stub", Version: "1.0.0", Protocol: plugin.ProtocolPlugin,
		ProtocolVersions: []int{1}, Run: plugin.Run{Command: "./" + name, Args: stubplugin.Options{Name: "stub", Version: "1.0.0"}.Flags()}, Capabilities: offer})
	if err == nil {
		err = os.WriteFile(filepath.Join(src, plugin.ManifestFile), raw, 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}

	hostID := plugins.Group + loader.Separator + plugins.HostID
	if owner, ok := cs.Owner(hostID); !ok || owner != profile.BundleLabel+"base" {
		t.Fatalf("before the install %s is owned by %q, %v; want base", hostID, owner, ok)
	}
	rep, _ := m.Inspect(ctx, src)
	if !rep.OK() {
		t.Fatalf("inspect: %v", rep.Err())
	}
	if _, err := m.Add(ctx, src, rep.Digest, offer, plugins.AddOptions{}); err != nil {
		t.Fatal(err)
	}

	path := profile.LayerPath(root, def.Name)
	layer, _, err := profile.ParseLayer(profile.ProfileLabel, path, []byte(read(t, path)))
	if err != nil {
		t.Fatal(err)
	}
	if len(layer.Ops) != 1 || layer.Ops[0].Kind != loader.OpInsert || layer.Ops[0].ID != plugins.Group {
		t.Fatalf("writable layer ops %+v, want one insert into %s", layer.Ops, plugins.Group)
	}
	var ids []string
	for _, e := range layer.Ops[0].Entries {
		ids = append(ids, e.ID+"="+e.Name)
	}
	if want := []string{plugins.ToolComponent + "=" + plugins.ToolComponent, "stub=" + plugins.EntryName}; !slices.Equal(ids, want) {
		t.Fatalf("inserted %v, want %v", ids, want)
	}
	if _, _, issues := loader.Compose(cs.Desired().Layers); len(issues) > 0 {
		t.Fatalf("composition issues after the install: %v", issues)
	}
	list, _ := m.List(ctx)
	var hosts []string
	for _, info := range list {
		if info.Name == plugins.HostName {
			hosts = append(hosts, info.ID)
		}
	}
	if !slices.Equal(hosts, []string{hostID}) {
		t.Fatalf("plugin.host entries %v, want only base's %s", hosts, hostID)
	}
	if owner, _ := cs.Owner(hostID); owner != profile.BundleLabel+"base" {
		t.Fatalf("after the install %s is owned by %q, want base", hostID, owner)
	}
}
