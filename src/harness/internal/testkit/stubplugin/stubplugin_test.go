package stubplugin_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubplugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/version"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/manifest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/proto"
)

// session starts the host side over a started stub.
func session(t *testing.T, p *stubplugin.Process, m *plugin.Manifest, grants []plugin.Capability) (*proto.Session, *testkit.Buffer) {
	t.Helper()
	logs := &testkit.Buffer{}
	s, err := proto.Start(context.Background(), p.Stdout, p.Stdin, proto.Config{
		Manifest: m, Grants: grants, StartupTimeout: 30 * time.Second,
		Log: slog.New(slog.NewTextHandler(logs, nil)),
	})
	if err != nil {
		t.Fatalf("%v\nstderr: %s", err, p.Stderr.String())
	}
	t.Cleanup(s.Close)
	return s, logs
}

func waitLog(t *testing.T, logs *testkit.Buffer, want string) string {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !strings.Contains(logs.String(), want) {
		if time.Now().After(deadline) {
			t.Fatalf("log never had %q:\n%s", want, logs.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	return logs.String()
}

func TestStubPlugin(t *testing.T) {
	bin := stubplugin.Build(t)

	// Scenario: ungranted capability refused (DH-D-EXT-3) [service:stub-plugin].
	t.Run("UngrantedCapabilityRefused", func(t *testing.T) {
		o := stubplugin.Options{Name: "hello", Version: "1.0.0", Request: plugin.MethodSubscribe, Params: `{"types":["message"]}`}
		p := stubplugin.Start(t, append([]string{bin}, o.Flags()...), t.TempDir())
		s, logs := session(t, p, &plugin.Manifest{Name: "hello", Version: "1.0.0"}, []plugin.Capability{{Name: plugin.CapToolsOffer}})
		out := waitLog(t, logs, "stub-plugin: host/subscribe ->")
		for _, want := range []string{
			"plugin message refused", "method=host/subscribe", "reason=plugin/capability-denied", "capability-not-granted", // the host's refusal
			`stub-plugin: host/subscribe -> plugin/capability-denied`, // what the plugin was answered
		} {
			if !strings.Contains(out, want) {
				t.Errorf("log lacks %q:\n%s", want, out)
			}
		}
		if s.Denials() != 1 {
			t.Fatalf("denials = %d", s.Denials())
		}
	})

	// Scenario: changed source does not change the approved copy (TC-20, INV-7,
	// M4-C-16): the plugin runs from the approved copy, whose digest is the
	// recorded one, after its source changed [service:stub-plugin, service:tempfs].
	t.Run("ApprovedCopyRunsAfterTheSourceChanged", func(t *testing.T) {
		exe := "stub-plugin"
		if runtime.GOOS == "windows" {
			exe += ".exe"
		}
		src := t.TempDir()
		b, err := os.ReadFile(bin)
		if err != nil {
			t.Fatal(err)
		}
		mf, _ := json.Marshal(map[string]any{
			"manifest": 1, "name": "hello", "version": "1.0.0", "title": "Hello", "protocol": "plugin",
			"protocolVersions": []int{1},
			"run":              map[string]any{"command": "./" + exe, "args": []string{"-name", "hello", "-version", "1.0.0", "-text-file", "greeting.txt"}},
			"requires":         map[string]string{"dsh": ">=0.4.0"},
			"capabilities":     []map[string]string{{"name": plugin.CapToolsOffer, "reason": "offers greet"}},
		})
		for name, body := range map[string][]byte{exe: b, "greeting.txt": []byte("hello from the approved copy"), plugin.ManifestFile: mf} {
			if err := os.WriteFile(filepath.Join(src, name), body, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		r := manifest.Inspect(src, manifest.Host{OS: runtime.GOOS, DSH: version.MustParse("0.4.2")})
		if !r.OK() {
			t.Fatal(r.Err())
		}
		recorded := r.Digest
		copyDir, err := manifest.Copy(src, filepath.Join(t.TempDir(), "plugins", "hello", "code"), recorded)
		if err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(filepath.Join(src, "greeting.txt"), []byte("changed after approval"), 0o644); err != nil {
			t.Fatal(err)
		}
		if !manifest.SourceChanged(src, recorded) {
			t.Fatal("the changed source was not reported changed")
		}
		if err := manifest.Verify(copyDir, recorded); err != nil {
			t.Fatalf("the approved copy does not verify: %v", err)
		}
		if got, _ := manifest.Digest(copyDir); got != recorded {
			t.Fatalf("copy digest %s, recorded %s", got, recorded)
		}

		run := r.Manifest.Run
		argv := append([]string{filepath.Join(copyDir, filepath.FromSlash(run.Command))}, run.Args...)
		p := stubplugin.Start(t, argv, copyDir)
		s, _ := session(t, p, r.Manifest, []plugin.Capability{{Name: plugin.CapToolsOffer}})
		if len(s.Tools()) != 1 || s.Tools()[0].Name != "greet" {
			t.Fatalf("tools %+v", s.Tools())
		}
		var res proto.CallResult
		if err := s.Call(context.Background(), plugin.MethodToolsCall, proto.ToolsCallParams{CallID: "c1", Name: "greet", Arguments: json.RawMessage(`{}`)}, &res); err != nil {
			t.Fatal(err)
		}
		if len(res.Content) != 1 || res.Content[0].Text != "hello from the approved copy" {
			t.Fatalf("greet = %+v, want the approved text", res)
		}
	})
}
