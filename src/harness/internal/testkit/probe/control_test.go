//go:build testhook

package probe_test

import (
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/probe"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
)

func TestMain(m *testing.M) { dshbin.Main(m) }

// TestTwoWebLaunchesShareEditsThroughTheControl (DH-E-BOOT-2's controls): two
// testhook `dsh web` launches on one home serve the probe report, apply a hook
// edit through config.Service.Apply that the other launch reloads, report a
// broken profile layer with its position, and after one takes the layer lock and
// is killed, the other's edit still succeeds within the lock bound.
func TestTwoWebLaunchesShareEditsThroughTheControl(t *testing.T) {
	bin := dshbin.Path(t, "testhook")
	home := temphome.New(t).Root()
	if err := os.MkdirAll(filepath.Join(home, probe.ControlDir), 0o700); err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Join(filepath.Dir(profile.UserLayerPath(home)), probe.BundleFile)
	if err := os.MkdirAll(filepath.Dir(bundle), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bundle, []byte(probe.Bundle), 0o600); err != nil {
		t.Fatal(err)
	}
	patch := profile.LayerPath(home, "web")
	if err := os.MkdirAll(filepath.Dir(patch), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(patch, []byte("[]\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	tokens := map[string]string{}
	start := func() (*launcher.Host, string) {
		h := launcher.Spawn(t, launcher.Program{Argv: []string{bin, "--home", home, "web", "--no-open", "--port", "0"}})
		base := filepath.Join(home, probe.ControlDir, strconv.Itoa(h.Process.Pid()))
		file := base + ".addr"
		deadline := time.Now().Add(30 * time.Second)
		for {
			if b, err := os.ReadFile(file); err == nil {
				tok, err := os.ReadFile(base + ".token")
				if err != nil {
					t.Fatalf("the address is published without its token: %v", err)
				}
				tokens[string(b)] = string(tok)
				return h, string(b)
			}
			if time.Now().After(deadline) {
				t.Fatalf("no control address at %s; stderr:\n%s", file, h.Stderr.String())
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	a, addrA := start()
	_, addrB := start()

	client := &http.Client{Timeout: 15 * time.Second}
	call := func(req *http.Request) (int, string) {
		t.Helper()
		if tok, ok := tokens[req.URL.Scheme+"://"+req.URL.Host]; ok && req.Header.Get(probe.TokenHeader) == "" {
			req.Header.Set(probe.TokenHeader, tok)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	get := func(addr, path string) string {
		req, _ := http.NewRequest(http.MethodGet, addr+path, nil)
		_, out := call(req)
		return out
	}
	post := func(addr, path string, form url.Values) (int, string) {
		req, _ := http.NewRequest(http.MethodPost, addr+path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return call(req)
	}
	until := func(what string, ok func() (string, bool)) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			out, done := ok()
			if done {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: last %q", what, out)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	line := regexp.MustCompile(`(?m)^probe[12] pid=\d+ starts=\d+ config=`)
	for _, addr := range []string{addrA, addrB} {
		until("both probes start", func() (string, bool) {
			out := get(addr, "/inspect")
			return out, len(line.FindAllString(out, -1)) == 2
		})
	}

	for _, tok := range []string{"none", tokens[addrB]} {
		for _, path := range []string{"/hook", "/hold"} {
			req, _ := http.NewRequest(http.MethodPost, addrA+path, strings.NewReader(url.Values{"edit": {"probe1.value=forged"}}.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set(probe.TokenHeader, tok)
			if code, out := call(req); code != http.StatusForbidden {
				t.Errorf("POST %s with token %q = %d %s, want 403", path, tok, code, out)
			}
		}
	}
	if b, _ := os.ReadFile(patch); string(b) != "[]\n" {
		t.Errorf("a refused call changed the profile layer:\n%s", b)
	}
	if code, out := post(addrA, "/hook", url.Values{"edit": {"probe1.value=one"}}); code != http.StatusOK {
		t.Fatalf("A's hook = %d %s", code, out)
	}
	until("B reloads A's edit", func() (string, bool) {
		out := get(addrB, "/inspect")
		return out, strings.Contains(out, `"value":"one"`)
	})
	if code, out := post(addrA, "/hook", url.Values{"edit": {"probe1"}}); code != http.StatusConflict {
		t.Errorf("a malformed edit = %d %s, want 409", code, out)
	}

	if err := os.WriteFile(patch, []byte("- id: probe1\n  merge: {value: [\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	position := regexp.MustCompile(regexp.QuoteMeta(patch) + `:\d+:\d+`)
	until("A reports the positioned rejection", func() (string, bool) {
		out := get(addrA, "/rejection")
		return out, position.MatchString(out)
	})
	if err := os.WriteFile(patch, []byte("- id: probe1\n  merge:\n    value: fixed\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if code, out := post(addrA, "/hold", nil); code != http.StatusOK {
		t.Fatalf("A's hold = %d %s", code, out)
	}
	if err := a.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if !a.Await(10 * time.Second) {
		t.Fatal("A did not die")
	}
	began := time.Now()
	if code, out := post(addrB, "/hook", url.Values{"edit": {"probe1.value=after-kill"}}); code != http.StatusOK {
		t.Fatalf("B's hook after A died holding the lock = %d %s", code, out)
	}
	if took := time.Since(began); took > 10*time.Second {
		t.Errorf("B's edit took %s", took)
	}
}
