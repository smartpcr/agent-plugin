package cli

import (
	"context"
	"io"
	"net/http"
	"net/http/cookiejar"
	"os/exec"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/updatefeed"
	"github.com/smartpcr/agent-plugin/src/harness/internal/update"
)

var (
	procLaunchLink = regexp.MustCompile(`(https?://[^\s"'<>/]+)/\?token=[A-Za-z0-9_\-]+`)
	procToken      = regexp.MustCompile(`token=[^\s"'<>&]*`)
	procRelease    = regexp.MustCompile(`id="about-release">([^<]*)<`)
)

// procHost is a web host started from a program file with its standard error
// on a pseudo-terminal, signed in to its page with the launch link it printed
// there.
type procHost struct {
	t      *testing.T
	cmd    *exec.Cmd
	exited chan struct{}
	client *http.Client
	origin string
}

// procStartHost starts `<exe> --home home web --port 0 --no-open`, reads its
// launch link from the terminal and exchanges it for a signed-in session. No
// failure message carries the link's token.
func procStartHost(t *testing.T, exe, home string) *procHost {
	t.Helper()
	ptm, pts := openPTY(t)
	var screen, out lockedBuffer
	read := make(chan struct{})
	go func() {
		defer close(read)
		buf := make([]byte, 4096)
		for {
			n, err := ptm.Read(buf)
			_, _ = screen.Write(buf[:n])
			if err != nil {
				return
			}
		}
	}()
	cmd := exec.Command(exe, "--home", home, "web", "--port", "0", "--no-open")
	cmd.Dir = t.TempDir()
	cmd.Stdout, cmd.Stderr = &out, pts
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p := &procHost{t: t, cmd: cmd, exited: make(chan struct{})}
	go func() { defer close(p.exited); _ = cmd.Wait() }()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-p.exited
		_, _ = pts.Close(), ptm.Close()
		<-read
	})

	var link []string
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	if err := procwait.Poll(ctx, func() bool {
		link = procLaunchLink.FindStringSubmatch(screen.String())
		select {
		case <-p.exited:
			return true
		default:
		}
		return link != nil
	}); err != nil || link == nil {
		t.Fatalf("the host printed no launch link (%v):\n%s\n%s", err,
			procToken.ReplaceAllString(screen.String(), "token=[redacted]"), out.String())
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	p.client, p.origin = &http.Client{Jar: jar, Timeout: 30 * time.Second}, link[1]
	t.Cleanup(p.client.CloseIdleConnections)
	if code, _ := p.get(link[0]); code != http.StatusOK {
		t.Fatalf("exchanging the launch link answered %d", code)
	}
	return p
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

// stop asks the host to end (SIGTERM) and waits for it, so its home can be
// started again.
func (p *procHost) stop() {
	p.t.Helper()
	if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		p.t.Fatal(err)
	}
	select {
	case <-p.exited:
	case <-time.After(time.Minute):
		p.t.Fatal("the host did not end within a minute of SIGTERM")
	}
}

// Scenario "Running host keeps its image (off Windows, P-27)": `dsh update
// --yes` from the copy a running host was started from swaps the file; the
// host still reports N with RestartPending, and once restarted reports N+1.
func TestARunningHostKeepsItsImageUntilRestarted(t *testing.T) {
	n, next := procBuild(t, procN), procBuild(t, procNext)
	exe, home := procCopy(t, n), procHome(t)
	host := procStartHost(t, exe, home)
	if rel, restart := host.about(); rel != procN || restart {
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
	var rel string
	var restart bool
	if err := procwait.Poll(ctx, func() bool { rel, restart = host.about(); return restart }); err != nil || rel != procN {
		t.Fatalf("after the swap the running host reports %q, restart pending %v; want %s and pending", rel, restart, procN)
	}

	host.stop()
	again := procStartHost(t, exe, home)
	if rel, restart := again.about(); rel != procNext || restart {
		t.Fatalf("after the restart the host reports %q, restart pending %v; want %s", rel, restart, procNext)
	}
}
