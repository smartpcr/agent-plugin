package cli

import (
	"context"
	"io"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/updatefeed"
	"github.com/smartpcr/agent-plugin/src/harness/internal/update"
)

// The real-process installer proofs (P-27): the built dsh_testupdatekey binary,
// a temp-dir copy of it, the updatefeed feed, and a web host started from that
// copy. The host prints its launch link only on a terminal (host.launch), so
// the swap proofs start it on a pseudo-terminal (a pseudoconsole on Windows) and
// read its /about page; the Windows refusal proof observes it through
// `dsh status --json`.

// Releases N and N+1 of the process proofs.
const (
	procN    = "0.50.7"
	procNext = "0.50.8"
)

var (
	procLaunchLink = regexp.MustCompile(`(https?://[^\s"'<>/]+)/\?token=[A-Za-z0-9_\-]+`)
	procToken      = regexp.MustCompile(`token=[^\s"'<>&]*`)
	procRelease    = regexp.MustCompile(`id="about-release">([^<]*)<`)
)

// procHost is a web host started from a program file on a terminal, signed in
// to its page with the launch link it printed there.
type procHost struct {
	t      *testing.T
	exited <-chan struct{}
	// end asks the host to end, as SIGTERM does.
	end    func() error
	client *http.Client
	origin string
}

// signIn reads the launch link from screen, the terminal's text so far, and
// exchanges it for a signed-in session; out is the host's other output for a
// failure. No failure message carries the link's token.
func (p *procHost) signIn(screen, out func() string) {
	p.t.Helper()
	var link []string
	ctx, cancel := context.WithTimeout(p.t.Context(), 2*time.Minute)
	defer cancel()
	if err := procwait.Poll(ctx, func() bool {
		link = procLaunchLink.FindStringSubmatch(screen())
		select {
		case <-p.exited:
			return true
		default:
		}
		return link != nil
	}); err != nil || link == nil {
		p.t.Fatalf("the host printed no launch link (%v):\n%s\n%s", err,
			procToken.ReplaceAllString(screen(), "token=[redacted]"), out())
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		p.t.Fatal(err)
	}
	p.client, p.origin = &http.Client{Jar: jar, Timeout: 30 * time.Second}, link[1]
	p.t.Cleanup(p.client.CloseIdleConnections)
	if code, _ := p.get(link[0]); code != http.StatusOK {
		p.t.Fatalf("exchanging the launch link answered %d", code)
	}
}

// get is a page request in English; a failure names only the token-free path.
func (p *procHost) get(u string) (int, string) {
	p.t.Helper()
	path := strings.SplitN(u, "?", 2)[0]
	req, err := http.NewRequestWithContext(p.t.Context(), http.MethodGet, u, nil)
	if err != nil {
		p.t.Fatalf("GET %s: building the request failed", path)
	}
	req.Header.Set("Accept", "text/html")
	req.Header.Set("Accept-Language", "en")
	resp, err := p.client.Do(req)
	if err != nil {
		p.t.Fatalf("GET %s failed", path) // err quotes the URL, the token included
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		p.t.Fatal(err)
	}
	return resp.StatusCode, string(b)
}

// about reads the running host's release and whether it shows RestartPending.
func (p *procHost) about() (release string, restart bool) {
	p.t.Helper()
	code, page := p.get(p.origin + "/about")
	m := procRelease.FindStringSubmatch(page)
	if code != http.StatusOK || m == nil || !strings.Contains(page, `id="about-update"`) {
		p.t.Fatalf("GET /about answered %d without the release or update.check:\n%s", code, page)
	}
	return m[1], strings.Contains(page, `data-product-row="update-restart"`)
}

// stop asks the host to end and waits for it, so its home can be started again.
func (p *procHost) stop() {
	p.t.Helper()
	if err := p.end(); err != nil {
		p.t.Fatal(err)
	}
	select {
	case <-p.exited:
	case <-time.After(time.Minute):
		p.t.Fatal("the host did not end within a minute of being asked to")
	}
}

// procSwapKeepsTheImage is the full swap of the swap proofs: start a host from a
// copy of n, `dsh update --yes` it to next from the valid feed, and check that
// the file is next with n beside it as .previous, that the running host still
// reports N with RestartPending, and that once restarted it reports N+1. start
// starts a host from a program file and home. It logs the build id the host
// reports before the update, after it and after the restart (the evidence the
// manual rows of P-27 quote).
func procSwapKeepsTheImage(t *testing.T, n, next string, start func(t *testing.T, exe, home string) *procHost) {
	t.Helper()
	exe, home := procCopy(t, n), procHome(t)
	host := start(t, exe, home)
	rel, restart := host.about()
	t.Logf("build id before the update: %s (restart pending %v, program sha256 %s)", rel, restart, fileSum(t, exe))
	if rel != procN || restart {
		t.Fatalf("before the update the host reports %q, restart pending %v", rel, restart)
	}

	code, out := procUpdate(t, exe, procFeed(t, updatefeed.Valid, procNext, next))
	if code != 0 {
		t.Fatalf("dsh update exited %d:\n%s", code, out)
	}
	if fileSum(t, exe) != fileSum(t, next) {
		t.Fatal("the program file is not N+1")
	}
	if fileSum(t, exe+".previous") != fileSum(t, n) {
		t.Fatal("the .previous file is not N")
	}
	// The page reads the program file's image on each request; the watcher's
	// notification follows within update.ImagePoll.
	ctx, cancel := context.WithTimeout(t.Context(), 2*update.ImagePoll)
	defer cancel()
	err := procwait.Poll(ctx, func() bool { rel, restart = host.about(); return restart })
	t.Logf("build id after the update: %s (restart pending %v, program sha256 %s)", rel, restart, fileSum(t, exe))
	if err != nil || rel != procN {
		t.Fatalf("after the swap the running host reports %q, restart pending %v; want %s and pending", rel, restart, procN)
	}

	host.stop()
	again := start(t, exe, home)
	rel, restart = again.about()
	t.Logf("build id after the restart: %s (restart pending %v)", rel, restart)
	if rel != procNext || restart {
		t.Fatalf("after the restart the host reports %q, restart pending %v; want %s", rel, restart, procNext)
	}
}

// procBuild is the dsh_testupdatekey build of ./cmd/dsh reporting version v
// (-X main.version, as a release is built); dshbin builds it once per test
// binary for each v.
func procBuild(t *testing.T, v string) string {
	t.Helper()
	flags := strings.TrimSpace(os.Getenv("GOFLAGS") + " -ldflags=-X=main.version=" + v)
	t.Setenv("GOFLAGS", flags)
	return dshbin.Path(t, "dsh_testupdatekey")
}

// procCopy copies the program at src into a temp dir of its own, as an
// installed dsh, and returns the copy's path.
func procCopy(t *testing.T, src string) string {
	t.Helper()
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(t.TempDir(), filepath.Base(src))
	if err := os.WriteFile(exe, b, 0o755); err != nil {
		t.Fatal(err)
	}
	return exe
}

// procFeed serves release next, whose archive holds the program at bin.
func procFeed(t *testing.T, v updatefeed.Variant, next, bin string) *updatefeed.Feed {
	t.Helper()
	b, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	archive, err := updatefeed.Archive(runtime.GOOS, b)
	if err != nil {
		t.Fatal(err)
	}
	return updatefeed.New(t, updatefeed.Options{Version: next, Variant: v,
		Archives: map[string][]byte{runtime.GOOS + "/" + runtime.GOARCH: archive}})
}

// procUpdate runs `<exe> update --yes --json` against feed and returns its exit
// code and standard output.
func procUpdate(t *testing.T, exe string, feed *updatefeed.Feed) (int, string) {
	t.Helper()
	h, err := launcher.Run(t, 3*time.Minute, launcher.Program{
		Argv: []string{exe, "--home", t.TempDir(), "update", "--yes", "--json"},
		Env:  []string{FeedEnv + "=" + feed.Origin()},
	})
	if err != nil {
		t.Fatalf("dsh update: %v\nstderr:\n%s", err, h.Stderr.String())
	}
	return h.Process.ExitCode(), h.Stdout.String() + h.Stderr.String()
}

// procHome is a host home with a short path: the host's control socket lives
// under it, and a Unix socket path (Windows too) is limited to about 100 bytes,
// which a t.TempDir named after a long test exceeds. It is registered before
// the host, so it is removed after the host's tree stopped.
func procHome(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "dshp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := procwait.Poll(ctx, func() bool { return os.RemoveAll(dir) == nil }); err != nil {
			t.Errorf("removing the host home %s: %v", dir, err)
		}
	})
	return dir
}

// Scenario "Tampered or foreign-key manifests refused": the built program,
// copied into a temp dir, refuses each release naming the failed check and
// leaves its own file unchanged.
func TestTheBuiltProgramRefusesAnUnverifiedRelease(t *testing.T) {
	n, next := procBuild(t, procN), procBuild(t, procNext)
	for _, v := range []updatefeed.Variant{updatefeed.Tampered, updatefeed.ForeignKey} {
		t.Run(v.String(), func(t *testing.T) {
			exe := procCopy(t, n)
			before := fileSum(t, exe)
			code, out := procUpdate(t, exe, procFeed(t, v, procNext, next))
			if code == 0 || !strings.Contains(out, string(update.ReasonSignature)) {
				t.Fatalf("exit %d, want a refusal naming %s:\n%s", code, update.ReasonSignature, out)
			}
			if fileSum(t, exe) != before {
				t.Fatal("the program file changed")
			}
			if _, err := os.Stat(exe + ".previous"); !os.IsNotExist(err) {
				t.Fatalf("a .previous file was left: %v", err)
			}
		})
	}
}
