package plugins_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/plugins"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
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

	m.Close()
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
