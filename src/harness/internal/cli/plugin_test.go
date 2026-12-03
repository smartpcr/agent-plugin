package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/plugins"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
)

// The dsh plugin commands manage a built-in profile's plugins through the one
// service: inspect prints the digest add must name, add writes one entry and the
// approved copy, disable and a protected refusal go through the same checks,
// and remove --purge takes the entry and the copy and leaves the operator's
// directory as it was.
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
	if r = dsh("remove", "--profile", "web", "--purge", "plugins:hello"); r.status != output.OK {
		t.Fatalf("remove --purge: %+v", r)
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
