package boot

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/permission"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/webhooksender"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/webhook"
)

// webhookHost is what the test reads of the running web host.
type webhookHost struct {
	runtime webhook.Runtime
	origin  string
	db      kv.DB
	perms   *permission.Service
}

// DH-D-XHOOKS-4, DH-D-XHOOKS-5: the shipped x.webhook bundle, turned on in the web
// profile with permission.presets beside it and nothing else, starts a session from
// a signed delivery, and the profile's own permission table holds it read-only.
func TestWebhookBundleStartsAReadOnlySessionInWeb(t *testing.T) {
	var def profile.Definition
	for _, d := range profile.Definitions() {
		if d.Name == profile.Web {
			def = d
		}
	}
	const key = "fixture webhook key" // no credential
	found := make(chan webhookHost, 1)
	probe := catalog.Item{Name: "x.webhook-probe", Component: cordis.Define("x.webhook-probe", func(ctx *cordis.Context, _ cordis.None) error {
		rt, err := webhook.Key.Get(ctx)
		if err != nil {
			return err
		}
		in, err := webhook.IngressKey.Get(ctx)
		if err != nil {
			return err
		}
		db, err := kv.DBKey.Get(ctx)
		if err != nil {
			return err
		}
		perms, err := permission.Key.Get(ctx)
		if err == nil {
			found <- webhookHost{runtime: rt, origin: in.Origin(), db: db, perms: perms}
		}
		return err
	}, cordis.WithInject(webhook.Key.Name(), webhook.IngressKey.Name(), kv.DBKey.Name(), permission.Key.Name()))}

	homeDir, folder := shortHome(t), t.TempDir()
	shipped, err := os.ReadFile(filepath.Join("profile", "bundles", "x.webhook.yml"))
	if err != nil {
		t.Fatal(err)
	}
	bundle := strings.ReplaceAll(string(shipped), "\r\n", "\n")
	for from, to := range map[string]string{
		"      disabled: true\n": "",
		"              addr: 127.0.0.1:3081\n": "              addr: 127.0.0.1:0\n" +
			"            rules:\n              - id: on-push\n                kind: github\n                source: github\n                events: [push]\n" +
			// An integer a float64 cannot hold reaches the rule exactly.
			"                where:\n                  - pointer: /id\n                    in: [9007199254740993]\n" +
			"                session:\n                  workspace: '" + folder + "'\n                  prompt: Summarise the push.\n" +
			"                  model:\n                    route: " + string(fakeRoute) + "\n                    model: " + fakemodel.ModelName + "\n",
	} {
		if strings.Count(bundle, from) != 1 {
			t.Fatalf("x.webhook.yml no longer holds %q once", from)
		}
		bundle = strings.Replace(bundle, from, to, 1)
	}
	overlay := filepath.Join(filepath.Dir(homeDir), "webhook.yml")
	temphome.Write(t, overlay, routeOverlay(def.Name)+"- insert:\n    - id: permission.presets\n      name: permission.presets\n    - id: probe\n      name: x.webhook-probe\n"+bundle)
	tr := fakemodel.NewTransport(t, fakemodel.Reply("Read it."))
	cat, err := catalog.Build(append(builtin.Sets(), []catalog.Item{routeItem(tr), probe})...)
	if err != nil {
		t.Fatal(err)
	}
	var tree []loader.EntryOptions
	app := launch.NewApp()
	var stderr testkit.Buffer
	opts := Options{
		Request: launch.Request{Args: []string{"dsh", def.Name}, Cwd: filepath.Dir(homeDir), Home: homeDir, Profile: def.Name, Overlays: []string{overlay},
			Environ: append(os.Environ(), "GITHUB_WEBHOOK="+key)},
		Profile: def, Catalog: cat, Steps: composedSteps{tree: &tree}, App: app, Stderr: &stderr,
	}
	done := runJoined(t, app, func() int { return Process(context.Background(), opts) })
	var host webhookHost
	wait := func(what string, got func(timeout <-chan time.Time) bool) {
		t.Helper()
		if !got(time.After(60 * time.Second)) {
			t.Fatalf("%s; entries %v:\n%s", what, entryIDs(tree), stderr.String())
		}
	}
	wait("no webhook runtime", func(timeout <-chan time.Time) bool {
		select {
		case host = <-found:
			return true
		case <-done:
		case <-timeout:
		}
		return false
	})
	wait("web never reached ready", func(timeout <-chan time.Time) bool {
		select {
		case <-app.Ready():
			return true
		case <-done:
		case <-timeout:
		}
		return false
	})
	reg, err := workspace.Open(t.Context(), host.db)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := reg.Add(t.Context(), folder)
	if err != nil {
		t.Fatal(err)
	}
	res, err := (webhooksender.Sender{URL: host.origin + "/x/webhook/github", Secret: key}).Send(t.Context(),
		webhooksender.Delivery{ID: "d-1", Event: "push", Body: []byte(`{"ref":"refs/heads/main","id":9007199254740993}`)})
	if err != nil || res.Status != http.StatusAccepted {
		t.Fatalf("delivery: %d %q, %v, want 202", res.Status, res.Body, err)
	}
	asked, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if err := tr.WaitRequests(asked, 1); err != nil {
		recs, _ := host.runtime.Records(webhook.Page{})
		t.Fatalf("no session asked the model: %v; %+v:\n%s", err, recs, stderr.String())
	}
	in, err := reg.Members(t.Context(), ws.ID)
	if err != nil || len(in) != 1 {
		t.Fatalf("workspace sessions %v, %v, want one", in, err)
	}
	if got, err := host.perms.Current(t.Context(), in[0]); err != nil || got != permission.PresetReadOnly {
		t.Errorf("permission preset %q, %v, want read-only", got, err)
	}
	// The stop waits for the delivery to settle; its record is read from the home.
	app.Stop(launch.Completed, output.OK)
	if status := <-done; status != output.OK {
		t.Fatalf("web stopped with %d:\n%s", status, stderr.String())
	}
	st, err := sqlite.Open(t.Context(), filepath.Join(homeDir, "dsh.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close(context.Background())
	ns, err := kv.Open(t.Context(), kv.DB(st), kv.Spec[webhook.Record]{Namespace: webhook.Namespace, Version: 1, Authority: kv.Authoritative})
	if err != nil {
		t.Fatal(err)
	}
	if rec, ok, err := ns.Get("github/d-1"); err != nil || !ok || rec.State != webhook.Admitted || rec.Session() != in[0] {
		t.Errorf("record %+v, %t, %v, want admitted with session %s", rec, ok, err, in[0])
	}
}
