//go:build scenario

package scenarios

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// cli4Session is a line host.testkit-sessions prints for each session it made.
var cli4Session = regexp.MustCompile(`testkit-session: (\d+) (\S+)`)

// cli4Position is a validate finding's file, line and column.
var cli4Position = regexp.MustCompile(`broken\.yml:\d+:\d+`)

// cli4Wait bounds each wait on the host.
const cli4Wait = 2 * time.Minute

// cli4Model is the replay provider: its first request ends its turn at once;
// every later one is an open stream that never finishes, so that session stays
// mid-turn while the host runs (held closes when the second arrives).
func cli4Model(t *testing.T) (url string, held <-chan struct{}) {
	t.Helper()
	arrived := make(chan struct{})
	var mu sync.Mutex
	n := 0
	srv := httptest.NewUnstartedServer(nil)
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		n++
		i := n
		if i == 2 {
			close(arrived)
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		if i == 1 {
			fmt.Fprint(w, "event: text\ndata: {\"text\":\"done\"}\n\nevent: finish\ndata: {\"reason\":\"stop\"}\n\n")
			return
		}
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	srv.Start()
	t.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })
	return srv.URL, arrived
}

// cli4Layer is the web layer: the replay route at url, host.testkit-sessions
// making two sessions in ws (the first turn ends, the second is held) and
// host.conversation pointed at the replay route.
func cli4Layer(url, ws string) string {
	q := strconv.Quote
	return "- insert:\n" +
		"    - id: route\n      name: llm.testkit-route\n      config:\n        id: cli4-replay\n        url: " + q(url) + "\n" +
		"    - id: sessions\n      name: host.testkit-sessions\n      config:\n        workspace: " + q(ws) + "\n        route: cli4-replay\n        prompts: [idle, busy]\n" +
		"- id: host.conversation\n  merge:\n    route: cli4-replay\n    models: [scripted]\n"
}

// TestAdminCommandsBesideALiveHost is the DH-E-CLI-4 scenario
// (docs/harness/areas/app-cli.md; DH-D-CLI-7; batch 38.4, guarded: it deletes
// sessions on a home a host is serving): the admin commands from a second
// process while a web host runs on the same home, on Linux and Windows (macOS
// returns with its stage).
//
// Given the testhook dsh, the scenario's home whose web layer selects the replay
// provider, a running dsh web on it holding one idle session and one mid-turn
// (host.testkit-sessions makes them, no sign-in) and a local plugin fixture
// directory (the stub plugin),
// When from a second process dsh config show web, dsh config validate of a
// broken layer, dsh session list --json, dsh session export of both, dsh session
// delete of each, dsh store check, dsh plugin inspect and dsh plugin add of the
// fixture run,
// Then config show attributes values to layers and creates no file; validate
// exits 78 (the command reference's status for a configuration issue) naming
// file, line and column, and the composition is unchanged; both exports
// re-import into a second empty home with equal event counts; deleting the
// mid-turn session exits 6 session/owned and the idle one is deleted and leaves
// the list; store check exits 0; plugin inspect changes nothing in the home and
// plugin add installs the fixture; the host keeps running.
// The shared home's listing is logged before and after the commands.
// Cleanup: dsh stop --yes; scenario.Run removes the homes.
//
//dsh:scenario DH-E-CLI-4
func TestAdminCommandsBesideALiveHost(t *testing.T) {
	scenario.Run(t, "DH-E-CLI-4", scenario.Needs{Deadline: 15 * time.Minute, OS: []string{"linux", "windows"}}, func(s *scenario.S) {
		bin := dshBinary(t, "testhook")
		url, held := cli4Model(t)
		profileLayer(t, s.Home, "web", cli4Layer(url, s.Workspace))
		env := []string{"DSH_HOME=" + s.Home}
		run := func(args ...string) dshRun {
			return runDsh(t, cli4Wait, env, bin, append([]string{"--home", s.Home}, args...)...)
		}
		h := startDshOnTerminalIn(t, s.Workspace, env, bin, "--home", s.Home, "web", "--port", "0", "--no-open")
		s.Cleanup(func() {
			_ = run("stop", "--yes")
			if !h.await(time.Minute) {
				_ = terminate(t, h)
				h.await(time.Minute)
			}
			if t.Failed() {
				t.Logf("the host wrote:\n%s", h.output())
			}
		})
		ids := map[string]string{}
		h.waitFor(t, cli4Wait, "two testkit sessions", func(out string) string {
			for _, m := range cli4Session.FindAllStringSubmatch(plainText(out), -1) {
				ids[m[1]] = m[2]
			}
			if len(ids) == 2 {
				return "ok"
			}
			return ""
		})
		select {
		case <-held:
		case <-time.After(cli4Wait):
			t.Fatalf("the second session's turn never reached the model:\n%s", h.output())
		}
		// The first request ended its turn; which session sent it is read from the
		// logs: the one whose export carries turn/end is idle.
		idle, busy := ids["0"], ids["1"]
		t.Logf("the shared home before: %q", storageHomeListing(t, s.Home))

		configFiles := func() []string { return storageHomeListing(t, filepath.Join(s.Home, "config")) }
		before, shown := configFiles(), run("config", "show", "web")
		if shown.code != 0 || !strings.Contains(shown.stdout, "cli4-replay") {
			t.Errorf("config show web exited %d without the layer's route:\n%s%s", shown.code, shown.stdout, shown.stderr)
		}
		if after := configFiles(); !slices.Equal(before, after) {
			t.Errorf("config show changed the configuration files: %q -> %q", before, after)
		}
		broken := filepath.Join(s.TempDir(), "broken.yml")
		if err := os.WriteFile(broken, []byte("- id: host.listen\n  merge:\n    port: [not, a, port\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if r := run("config", "validate", "--profile", "web", broken); r.code != 78 || !cli4Position.MatchString(r.stdout+r.stderr) {
			t.Errorf("config validate of a broken layer exited %d, want 78 naming file, line and column:\n%s%s", r.code, r.stdout, r.stderr)
		}
		if again := run("config", "show", "web"); again.stdout != shown.stdout {
			t.Errorf("the composition changed after validate:\n%s", again.stdout)
		}

		listed := run("session", "list", "--json")
		var docs []struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal([]byte(listed.stdout), &docs); listed.code != 0 || err != nil || len(docs) != 2 {
			t.Fatalf("session list --json exited %d with %d sessions: %v\n%s%s", listed.code, len(docs), err, listed.stdout, listed.stderr)
		}
		other := filepath.Join(s.TempDir(), "home2")
		turnEnded := map[string]bool{}
		for _, id := range []string{idle, busy} {
			file := filepath.Join(s.TempDir(), id+".dshx")
			var exp, imp struct {
				Events int64 `json:"events"`
			}
			r := run("session", "export", id, "--out", file, "--json")
			if r.code != 0 || json.Unmarshal([]byte(r.stdout), &exp) != nil {
				t.Errorf("session export %s exited %d:\n%s%s", id, r.code, r.stdout, r.stderr)
				continue
			}
			data, _ := os.ReadFile(file)
			turnEnded[id] = strings.Contains(string(data), "turn/end")
			i := runDsh(t, cli4Wait, nil, bin, "--home", other, "session", "import", file, "--json")
			if i.code != 0 || json.Unmarshal([]byte(i.stdout), &imp) != nil || imp.Events != exp.Events {
				t.Errorf("re-importing %s into an empty home exited %d, events %d, want %d:\n%s%s", id, i.code, imp.Events, exp.Events, i.stdout, i.stderr)
			}
		}
		if turnEnded[busy] && !turnEnded[idle] {
			idle, busy = busy, idle
		}

		if r := run("session", "delete", busy); r.code != 6 || !strings.Contains(r.stderr, "session/owned") {
			t.Errorf("deleting the mid-turn session exited %d, want 6 session/owned:\n%s%s", r.code, r.stdout, r.stderr)
		}
		if r := run("session", "delete", idle); r.code != 0 {
			t.Errorf("deleting the idle session exited %d:\n%s%s", r.code, r.stdout, r.stderr)
		}
		if r := run("session", "list"); strings.Contains(r.stdout, idle) || !strings.Contains(r.stdout, busy) {
			t.Errorf("the list after the deletes is %q, want %s and not %s", r.stdout, busy, idle)
		}
		if r := run("store", "check"); r.code != 0 {
			t.Errorf("store check exited %d:\n%s%s", r.code, r.stdout, r.stderr)
		}

		fixture := filepath.Join(s.TempDir(), "stub")
		boot3Version(t, fixture, launcher.Build(t, ".", stubPluginPackage), "1.0.0")
		home := storageHomeListing(t, s.Home)
		ins := run("plugin", "inspect", fixture)
		if ins.code != 0 || !strings.Contains(ins.stdout, "requests "+plugin3Offer) {
			t.Fatalf("plugin inspect exited %d without the requested capability:\n%s%s", ins.code, ins.stdout, ins.stderr)
		}
		if after := storageHomeListing(t, s.Home); !slices.Equal(home, after) {
			t.Errorf("plugin inspect changed the home: %q -> %q", home, after)
		}
		if r := run("plugin", "add", "--profile", "web", "--digest", boot3DigestOf(t, ins.stdout), "--grant", plugin3Offer, fixture); r.code != 0 {
			t.Errorf("plugin add exited %d:\n%s%s", r.code, r.stdout, r.stderr)
		}
		if r := run("status"); r.code != 0 {
			t.Errorf("the host stopped serving during the admin commands: status exited %d:\n%s%s", r.code, r.stdout, r.stderr)
		}
		t.Logf("the shared home after: %q", storageHomeListing(t, s.Home))
	})
}
