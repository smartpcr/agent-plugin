package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/plugins"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	hostlaunch "github.com/smartpcr/agent-plugin/src/harness/internal/host/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/fsx"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/host"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/featureguide"
)

// The dsh plugin commands manage a built-in profile's plugins through the one
// service: inspect prints the digest add must name, add writes one entry and the
// approved copy, disable and a protected refusal go through the same checks,
// revoke and grant rewrite the grant record, a grant at a replaced directory's
// digest re-approves it, and remove --purge under a running owner keeps the
// copy until dsh plugin purge retries it; the operator's directory is never
// changed.
//
//dsh:test DH-T-BOOT-20
func TestPluginCommandsManageAProfile(t *testing.T) {
	root := t.TempDir()
	src := t.TempDir()
	manifestText := `{"manifest": 1, "name": "hello", "version": "1.0.0", "protocol": "plugin", "protocolVersions": [1],
  "run": {"command": "./bin/hello"}, "capabilities": [{"name": "tools.offer", "reason": "offers greet"}]}`
	if err := os.MkdirAll(filepath.Join(src, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{plugin.ManifestFile: manifestText, "bin/hello": "#!/bin/sh\n"} {
		if err := os.WriteFile(filepath.Join(src, filepath.FromSlash(name)), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	dsh := func(args ...string) run {
		return adminRun(t, "", append([]string{"--home", root, "plugin"}, args...)...)
	}

	r := dsh("inspect", "--json", src)
	var rep struct{ Digest string }
	if r.status != output.OK || json.Unmarshal([]byte(r.stdout), &rep) != nil || rep.Digest == "" {
		t.Fatalf("inspect: %+v", r)
	}
	// The text report names the start command and the confining backend.
	if r = dsh("inspect", src); r.status != output.OK || !strings.Contains(r.stdout, "command ./bin/hello") || !strings.Contains(r.stdout, "\nbackend ") {
		t.Fatalf("inspect lacks the command or the backend: %+v", r)
	}
	if r = dsh("add", "--profile", "web", "--grant", "tools.offer", src); r.status != output.Usage {
		t.Fatalf("add without --digest: %+v", r)
	}
	if r = dsh("add", "--profile", "web", "--digest", rep.Digest, "--grant", "session.events.read", src); r.status == output.OK {
		t.Fatalf("add with a grant the manifest does not request: %+v", r)
	}
	if r = dsh("add", "--profile", "web", "--digest", rep.Digest, "--grant", "tools.offer", src); r.status != output.OK {
		t.Fatalf("add: %+v", r)
	}
	layer, err := os.ReadFile(profile.LayerPath(root, "web"))
	if err != nil || !strings.Contains(string(layer), rep.Digest) || !strings.Contains(string(layer), plugins.EntryName) {
		t.Fatalf("profile layer after add (%v):\n%s", err, layer)
	}
	copies := filepath.Join(root, "plugins", "hello")
	if _, err := os.Stat(copies); err != nil {
		t.Fatalf("no approved copy: %v", err)
	}

	r = dsh("list", "--profile", "web", "--json")
	var list []plugins.Info
	if r.status != output.OK || json.Unmarshal([]byte(r.stdout), &list) != nil {
		t.Fatalf("list: %+v", r)
	}
	var found bool
	for _, i := range list {
		found = found || (i.ID == "plugins:hello" && i.Name == plugins.EntryName && !i.Disabled)
	}
	if !found {
		t.Fatalf("list lacks plugins:hello: %s", r.stdout)
	}

	if r = dsh("disable", "--profile", "web", "plugins:hello"); r.status != output.OK {
		t.Fatalf("disable: %+v", r)
	}
	if r = dsh("remove", "--profile", "web", "nope"); r.status == output.OK {
		t.Fatalf("remove of a missing entry: %+v", r)
	}
	if r = dsh("revoke", "--profile", "web", "--grant", "tools.offer", "plugins:hello"); r.status != output.OK {
		t.Fatalf("revoke: %+v", r)
	}
	if r = dsh("revoke", "--profile", "web", "--grant", "tools.offer", "plugins:hello"); r.status != output.Invalid {
		t.Fatalf("revoke of a grant not held: %+v", r)
	}
	if r = dsh("grant", "--profile", "web", "--digest", rep.Digest, "--grant", "tools.offer", "plugins:hello"); r.status != output.OK {
		t.Fatalf("grant: %+v", r)
	}
	if r = dsh("restart", "--profile", "web", "plugins:hello"); r.status != output.OK {
		t.Fatalf("restart: %+v", r)
	}
	if layer, _ := os.ReadFile(profile.LayerPath(root, "web")); !strings.Contains(string(layer), "generation") {
		t.Fatalf("restart wrote no generation:\n%s", layer)
	}

	// Replacing the directory is: replace, inspect, grant at the new digest.
	manifestText = strings.Replace(manifestText, `"1.0.0"`, `"1.1.0"`, 1)
	if err := os.WriteFile(filepath.Join(src, plugin.ManifestFile), []byte(manifestText), 0o600); err != nil {
		t.Fatal(err)
	}
	if r = dsh("grant", "--profile", "web", "--digest", rep.Digest, "plugins:hello"); r.status != output.OK {
		t.Fatalf("grant at the recorded digest after the directory moved: %+v", r)
	}
	r = dsh("inspect", "--json", src)
	var next struct{ Digest string }
	if json.Unmarshal([]byte(r.stdout), &next) != nil || next.Digest == rep.Digest {
		t.Fatalf("inspect of the replacement: %+v", r)
	}
	if r = dsh("grant", "--profile", "web", "--digest", next.Digest, "plugins:hello"); r.status != output.OK {
		t.Fatalf("replacement grant: %+v", r)
	}
	r = dsh("list", "--profile", "web", "--json")
	if !strings.Contains(r.stdout, "plugins:hello") {
		t.Fatalf("list after replacement: %+v", r)
	}

	owner, err := fsx.TryLock(host.LockPath(root, "hello"))
	if err != nil {
		t.Fatal(err)
	}
	if r = dsh("remove", "--profile", "web", "--purge", "plugins:hello"); r.status != output.Busy || !strings.Contains(r.stderr, "dsh plugin purge hello") {
		t.Fatalf("remove --purge under a running owner: %+v", r)
	}
	if _, err := os.Stat(copies); err != nil {
		t.Fatalf("a refused purge took the copy: %v", err)
	}
	if err := owner.Unlock(); err != nil {
		t.Fatal(err)
	}
	if r = dsh("purge", "--profile", "web", "hello"); r.status != output.OK {
		t.Fatalf("purge retry: %+v", r)
	}
	if _, err := os.Stat(copies); !os.IsNotExist(err) {
		t.Fatalf("purge left the approved copy: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(src, plugin.ManifestFile)); string(got) != manifestText {
		t.Fatal("the operator's directory changed")
	}
	r = dsh("list", "--profile", "web")
	if r.status != output.OK || strings.Contains(r.stdout, "plugins:hello") {
		t.Fatalf("list after remove: %+v", r)
	}
}

// Scenario "The feature guide's owner commands run" (P-161 (4)): the example
// command the optional-features skill gives for each profile, taken from its
// text verbatim, switches the bundle on in that profile's own layer.
func TestFeatureGuideCommandsRun(t *testing.T) {
	const id = "x.reasoning-translation"
	bundle, err := os.ReadFile(filepath.Join("..", "boot", "profile", "bundles", id+".yml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{profile.Web, profile.Headless} {
		t.Run(name, func(t *testing.T) {
			command := "dsh plugin enable --profile " + name + " " + id
			if text := featureguide.Body(nil); !strings.Contains(text, "`"+command+"`") {
				t.Fatalf("the skill text does not give %q:\n%s", command, text)
			}
			root := temphome.Dir(t)
			layer := temphome.Layer(t, root, name, string(bundle))
			dsh := func(line string) run {
				return adminRun(t, "", append([]string{"--home", root}, strings.Fields(line)[1:]...)...)
			}
			if r := dsh(command); r.status != output.OK || strings.Contains(r.stderr, "missing --profile") {
				t.Fatalf("%s: %+v", command, r)
			}
			r := dsh("dsh plugin list --profile " + name + " --json")
			var list []plugins.Info
			if r.status != output.OK || json.Unmarshal([]byte(r.stdout), &list) != nil {
				t.Fatalf("list: %+v", r)
			}
			if i := slices.IndexFunc(list, func(i plugins.Info) bool { return i.ID == id }); i < 0 || list[i].Disabled {
				t.Errorf("the listing does not show %s enabled: %s", id, r.stdout)
			}
			data, err := os.ReadFile(layer)
			if err != nil {
				t.Fatal(err)
			}
			l, issues, err := profile.ParseLayer(name, layer, data)
			if err != nil || len(issues) > 0 || len(l.Ops) != 2 {
				t.Fatalf("the layer holds %d ops (%v %v), want the bundle's and one more:\n%s", len(l.Ops), err, issues, data)
			}
			if op := l.Ops[1]; op.Kind != loader.OpOverride || op.ID != id || len(op.Set) != 1 || string(op.Set["disabled"]) != "false" {
				t.Errorf("the last op is %+v, want override %s disabled false", op, id)
			}
		})
	}
}

// dsh plugin list reports each running host's plugin state from its runtime
// record: a plain launch, or a safe one of another profile, leaves the entry
// enabled; a safe launch beside an ordinary host of the profile is mixed, naming
// the safe launch; with only safe launches running it is off. The configuration
// keeps the entry enabled throughout.
//
//dsh:test DH-T-BOOT-20
func TestPluginListShowsASafeLaunchOff(t *testing.T) {
	// A short home, so the control socket's path fits the system's limit.
	root, err := os.MkdirTemp("", "dsh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	src := t.TempDir()
	manifestText := `{"manifest": 1, "name": "hello", "version": "1.0.0", "protocol": "plugin", "protocolVersions": [1],
  "run": {"command": "./bin/hello"}, "capabilities": [{"name": "tools.offer", "reason": "offers greet"}]}`
	if err := os.MkdirAll(filepath.Join(src, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{plugin.ManifestFile: manifestText, "bin/hello": "#!/bin/sh\n"} {
		if err := os.WriteFile(filepath.Join(src, filepath.FromSlash(name)), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	dsh := func(args ...string) run {
		return adminRun(t, "", append([]string{"--home", root, "plugin"}, args...)...)
	}
	r := dsh("inspect", "--json", src)
	var rep struct{ Digest string }
	if r.status != output.OK || json.Unmarshal([]byte(r.stdout), &rep) != nil {
		t.Fatalf("inspect: %+v", r)
	}
	if r = dsh("add", "--profile", "web", "--digest", rep.Digest, "--grant", "tools.offer", src); r.status != output.OK {
		t.Fatalf("add: %+v", r)
	}
	hello := func() plugins.Info {
		t.Helper()
		r := dsh("list", "--profile", "web", "--json")
		var list []plugins.Info
		if r.status != output.OK || json.Unmarshal([]byte(r.stdout), &list) != nil {
			t.Fatalf("list: %+v", r)
		}
		for _, i := range list {
			if i.ID == "plugins:hello" {
				return i
			}
		}
		t.Fatalf("list lacks plugins:hello: %s", r.stdout)
		return plugins.Info{}
	}
	host := func(origin, profileName string, safe bool) *hostlaunch.Host {
		t.Helper()
		h, err := hostlaunch.Start(context.Background(), hostlaunch.Options{
			Config: hostlaunch.Config{RunDir: home.New(root).Run(), Profile: profileName}, Safe: safe, Origin: origin,
			Mint:   func() (string, error) { return origin + "/#t=x", nil },
			Opener: func(context.Context, string) error { return nil },
			Getenv: func(k string) string { return map[string]string{"DISPLAY": ":0"}[k] },
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.Close() })
		return h
	}

	plain := host("http://127.0.0.1:1", "web", false)
	host("http://127.0.0.1:2", "headless", true)
	if i := hello(); i.Off != "" || i.Disabled {
		t.Fatalf("a plain web launch and a safe headless one: %+v, want enabled", i)
	}
	// The ordinary web host still runs the entry: the state is mixed and names
	// the safe launch, never an unqualified off.
	host("http://127.0.0.1:3", "web", true)
	if i := hello(); i.Off != plugins.OffSomeLaunches || !slices.Equal(i.SafeHosts, []int{os.Getpid()}) || i.Disabled {
		t.Fatalf("a safe web launch beside an ordinary one: %+v, want %s naming pid %d", i, plugins.OffSomeLaunches, os.Getpid())
	}
	want := fmt.Sprintf("plugins:hello\t%s\tmixed (off in safe launch pid %d, enabled in the other hosts)\t", plugins.EntryName, os.Getpid())
	if r = dsh("list", "--profile", "web"); r.status != output.OK || !strings.Contains(r.stdout, want) {
		t.Fatalf("list text with mixed launches: %+v", r)
	}
	// Once the ordinary host stops, every running web host is safe: off.
	if err := plain.Close(); err != nil {
		t.Fatal(err)
	}
	if i := hello(); i.Off != plugins.OffSafeLaunch || i.Disabled {
		t.Fatalf("a safe web launch: %+v, want off (%s) and still enabled in the configuration", i, plugins.OffSafeLaunch)
	}
	if r = dsh("list", "--profile", "web"); r.status != output.OK || !strings.Contains(r.stdout, "plugins:hello\t"+plugins.EntryName+"\toff (safe launch)\t") {
		t.Fatalf("list text under a safe launch: %+v", r)
	}
}
