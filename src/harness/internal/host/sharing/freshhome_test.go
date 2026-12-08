package sharing_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/auth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/uploadsink"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
)

// m5Kinds are the eight registry kinds that get their first production sender
// in M5 (architecture.md sec. 2, "M5 optional sender kinds").
var m5Kinds = []sharing.Kind{
	sharing.SessionUpload, sharing.SessionLogContribution, sharing.Feedback, sharing.Analytics,
	sharing.Telemetry, sharing.UpdateCheck, sharing.Translation, sharing.SpeechAudio,
}

// browse is the x.browse probe: it hands over the host's sign-in service, so
// the test can sign in through a fresh launch link once the launch is ready.
func browse(got chan<- auth.Service) catalog.Item {
	return catalog.Item{Name: "x.browse", Component: cordis.Define("x.browse", func(ctx *cordis.Context, _ cordis.None) error {
		a, err := auth.Key.Get(ctx)
		if err == nil {
			select {
			case got <- a:
			default:
			}
		}
		return err
	}, cordis.WithInject(auth.Key.Name()))}
}

// signIn follows a fresh launch link and opens the shell's landing page again
// (setup, on a fresh home): the shell's page path runs twice.
func signIn(a auth.Service) error {
	link, err := a.Mint()
	if err != nil {
		return err
	}
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, Timeout: 30 * time.Second}
	for i, u := range []string{link, strings.SplitN(link, "?", 2)[0]} {
		resp, err := c.Get(u)
		if err != nil {
			return err
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("GET %d of the landing page: %s", i+1, resp.Status)
		}
	}
	return nil
}

// launchOn boots def on a fresh temp home whose every M5 kind's endpoint is
// the sink, with the extra overlay layer, the egress recorder in place of
// util.egress (any request but to the sink fails the test) and probe in the
// catalogue; when ready it runs while (if any), then stops the launch.
func launchOn(t *testing.T, def profile.Definition, sink *uploadsink.Sink, layer string, probe *catalog.Item, while func()) *egresstest.Recorder {
	t.Helper()
	dir, err := os.MkdirTemp("", "dshs-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	homeDir := filepath.Join(dir, "home")
	var kinds strings.Builder
	for _, k := range m5Kinds {
		fmt.Fprintf(&kinds, "      %s:\n        endpoint: %s\n", k, sink.Endpoint(string(k)))
	}
	overlay := "- id: sharing\n  name: host.sharing\n  merge:\n    kinds:\n" + kinds.String() + layer
	if def.Name == profile.Web {
		overlay += "- id: host.listen\n  name: host.listen\n  merge:\n    port: 0\n" +
			"- id: host.launch\n  name: host.launch\n  merge:\n    open: false\n    print: false\n"
	}
	file := filepath.Join(dir, "overlay.yml")
	temphome.Write(t, file, overlay)

	rec := egresstest.New(t, sink.Origin())
	sets := builtin.Sets()
	for _, set := range sets {
		for i := range set {
			if set[i].Name == egress.Name {
				set[i].Component = rec.Component()
			}
		}
	}
	if probe != nil {
		sets = append(sets, []catalog.Item{*probe})
	}
	cat, err := catalog.Build(sets...)
	if err != nil {
		t.Fatal(err)
	}
	app := launch.NewApp()
	var stderr testkit.Buffer
	opts := boot.Options{
		Request: launch.Request{Args: []string{"dsh", def.Name}, Cwd: dir, Home: homeDir, Profile: def.Name, Overlays: []string{file}},
		Profile: def, Catalog: cat, App: app, Stderr: &stderr,
	}
	// The headless runner and the sdk carrier read an input nobody writes.
	in, w := io.Pipe()
	t.Cleanup(func() { _ = w.Close() })
	opts.Stdio = &launch.Stdio{In: in, Out: io.Discard}
	done := make(chan int, 1)
	go func() { done <- boot.Process(context.Background(), opts) }()
	select {
	case <-app.Ready():
	case status := <-done:
		t.Fatalf("%s ended with %d before ready:\n%s", def.Name, status, stderr.String())
	case <-time.After(60 * time.Second):
		t.Fatalf("%s never reached ready:\n%s", def.Name, stderr.String())
	}
	if while != nil {
		while()
	}
	app.Stop(launch.Completed, output.OK)
	select {
	case status := <-done:
		if status != output.OK {
			t.Fatalf("%s stopped with %d:\n%s", def.Name, status, stderr.String())
		}
	case <-time.After(60 * time.Second):
		t.Fatalf("%s did not stop:\n%s", def.Name, stderr.String())
	}
	return rec
}

// M5-TC-07, INV-M5-1: every shipped profile, launched on a fresh home whose M5
// sender kinds all name the recording collector, sends nothing -- no request
// leaves the egress at all -- while the shell is used.
//
//dsh:test DH-T-HOST-22
func TestAFreshHomeSendsNothingInAnyProfile(t *testing.T) {
	for _, def := range profile.Definitions() {
		t.Run(def.Name, func(t *testing.T) {
			sink := uploadsink.New(t)
			var probe *catalog.Item
			got := make(chan auth.Service, 1)
			insert := ""
			if def.Name == profile.Web {
				p := browse(got)
				probe, insert = &p, "- insert:\n    - id: browse\n      name: x.browse\n"
			}
			rec := launchOn(t, def, sink, insert, probe, func() {
				if def.Name == profile.Web {
					if err := signIn(<-got); err != nil {
						t.Errorf("the shell: %v", err)
					}
				}
			})
			if reqs := rec.Requests(); len(reqs) != 0 {
				t.Errorf("a fresh %s home made %d requests: %+v", def.Name, len(reqs), reqs)
			}
			if n := sink.Count(); n != 0 {
				t.Errorf("the collector got %d requests from a fresh %s home", n, def.Name)
			}
		})
	}
}

// M5-TC-07, INV-M5-1: each M5 kind turned on by itself in the web profile,
// with the typed channels and usage counting mounted as the layer that opts in
// inserts them: the shell's page views reach the collector only under
// analytics, as declared ui.page_view events, and no request reaches any other
// kind's endpoint. A kind whose sender is not built yet sends nothing.
//
//dsh:test DH-T-HOST-22
//dsh:test DH-T-UICORE-15
func TestEachM5KindOnByItselfSendsOnlyItsOwn(t *testing.T) {
	def, err := profile.Lookup(profile.Web)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range m5Kinds {
		t.Run(string(k), func(t *testing.T) {
			sink := uploadsink.New(t)
			got := make(chan auth.Service, 1)
			probe := browse(got)
			layer := fmt.Sprintf("- id: sharing\n  name: host.sharing\n  merge:\n    kinds:\n      %s:\n        enabled: true\n", k) +
				"- insert:\n    - id: otlplog\n      name: host.otlplog\n" +
				"    - id: report\n      name: host.report\n      config:\n        flushInterval: 10000000\n" +
				"    - id: usage\n      name: ui.usage\n" +
				"    - id: browse\n      name: x.browse\n"
			launchOn(t, def, sink, layer, &probe, func() {
				if err := signIn(<-got); err != nil {
					t.Errorf("the shell: %v", err)
				}
				if k == sharing.Analytics && !sink.Wait(10*time.Second, func(r []uploadsink.Request) bool { return len(r) > 0 }) {
					t.Error("no page view reached the collector under analytics")
				}
			})
			kinds := sink.Kinds()
			switch {
			case k == sharing.Analytics:
				if !slices.Equal(kinds, []string{string(k)}) {
					t.Errorf("requests reached %v, want only %s", kinds, k)
				}
				for _, r := range sink.Requests() {
					if !strings.Contains(string(r.Body), `"ui.page_view"`) || !strings.Contains(string(r.Body), `{"key":"view","value":{"stringValue":"setup"}}`) {
						t.Errorf("an analytics request is not the setup page view: %s", r.Body)
					}
				}
			case len(kinds) != 0:
				t.Errorf("with only %s on, requests reached %v", k, kinds)
			}
		})
	}
}
