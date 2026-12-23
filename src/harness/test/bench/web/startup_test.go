package web

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/bench"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
)

func TestMain(m *testing.M) { dshbin.Main(m) }

// termHost is the terminal dsh web is run on: it prints its launch link only
// on a character device.
const termHost = "./internal/testkit/web/testdata/termhost"

var (
	launchLink = regexp.MustCompile(`https?://127\.0\.0\.1:[0-9]+/\?token=[A-Za-z0-9_\-]+`)
	control    = regexp.MustCompile(`\x1b(\[[0-9;?]*[ -/]*[@-~]|\][^\x07\x1b]*(\x07|\x1b\\)|[@-Z\\-_])`)
)

// embedded lists every file the UI packages embed, by absolute path.
func embedded(t *testing.T) []string {
	t.Helper()
	mod, err := dshbin.ModuleDir()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "list", "-f", `{{$d := .Dir}}{{range .EmbedFiles}}{{$d}}/{{.}}{{"\n"}}{{end}}`, "./internal/ui/...")
	cmd.Dir = mod
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	files := strings.Fields(string(out))
	if len(files) == 0 {
		t.Fatal("the UI packages embed nothing")
	}
	return files
}

// firstParty reports whether an embedded file is one of the project's own
// scripts: a .js file, not a vendored library nor htmx.
func firstParty(path string) bool {
	p := filepath.ToSlash(path)
	return strings.HasSuffix(p, ".js") && !strings.Contains(p, "/vendor/") && !strings.Contains(p, "/htmx/")
}

// TestBudgetEmbeddedUIBytes: the bytes the UI embeds, and the first-party
// script bytes among them, are within their caps (DH-ADR-WEBAPP-7).
func TestBudgetEmbeddedUIBytes(t *testing.T) {
	var all, scripts int64
	n := 0
	for _, f := range embedded(t) {
		fi, err := os.Stat(f)
		if err != nil {
			t.Fatal(err)
		}
		all += fi.Size()
		if firstParty(f) {
			scripts += fi.Size()
			n++
		}
	}
	if n == 0 {
		t.Fatal("no first-party script among the embedded files")
	}
	for _, m := range []struct {
		cap  string
		size int64
	}{{"embedded-ui-bytes", all}, {"first-party-script-bytes", scripts}} {
		c, ok := bench.FindCap(m.cap)
		if !ok || c.Over(m.size) {
			t.Errorf("%s: %d bytes, over the %d-byte cap", m.cap, m.size, c.Max)
			continue
		}
		t.Logf("ok %s %d bytes (cap %d)", m.cap, m.size, c.Max)
	}
}

// TestBudgetFirstPartyExcludesLibraries: the script count leaves out the
// vendored libraries and htmx, and keeps the project's own scripts.
func TestBudgetFirstPartyExcludesLibraries(t *testing.T) {
	for p, want := range map[string]bool{
		"/m/internal/ui/assets/files/stream.js":          true,
		"/m/internal/ui/product/notify.js":               true,
		`C:\m\internal\ui\composer\composer.js`:          true,
		"/m/internal/ui/assets/files/htmx/htmx.min.js":   false,
		"/m/internal/ui/vendor/files/xterm/xterm.mjs":    false,
		"/m/internal/ui/vendor/files/lexical/x.prod.mjs": false,
		"/m/internal/ui/assets/files/style.css":          false,
	} {
		if firstParty(p) != want {
			t.Errorf("firstParty(%s) = %v, want %v", p, !want, want)
		}
	}
}

// TestBudgetLaunchToURL: from starting `dsh web` on a fresh home to its
// launch link on the terminal, judged on the median of fresh homes. The builds
// and one untimed launch (the first run of a new binary, which a scanner may
// hold) happen before the clock starts.
func TestBudgetLaunchToURL(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and launches dsh")
	}
	bin := dshbin.Path(t)
	host := dshbin.Program(t, termHost)
	b, _ := bench.Find("launch-to-url")
	if _, err := launch(t, host, bin); err != nil {
		t.Fatalf("warm-up: %v", err)
	}
	samples := make([]time.Duration, 0, bench.Samples)
	for i := range bench.Samples {
		took, err := launch(t, host, bin)
		if err != nil {
			t.Fatalf("run %d: %v", i+1, err)
		}
		samples = append(samples, took)
	}
	r, err := bench.Judge(b, samples)
	if err != nil {
		t.Fatal(err)
	}
	t.Log(r)
	if !r.Pass && !raceEnabled { // -race: measure() explains
		t.Fatalf("over budget: %v", r)
	}
}

// launch runs `dsh web` on a fresh home until it prints its launch link and
// returns how long that took.
func launch(t *testing.T, host, bin string) (time.Duration, error) {
	// A home under t.TempDir() can put dsh web's socket past the AF_UNIX path
	// limit under a long TMP (the budget gate's), so it sits directly under the
	// temp directory.
	root, err := shortLaunchHome(os.TempDir())
	if err != nil {
		t.Fatalf("launch home: %v", err)
	}
	t.Cleanup(func() { removeLaunchHome(t, filepath.Dir(root)) })
	start := time.Now()
	h := launcher.Spawn(t, launcher.Program{
		Argv: []string{host, bin, "--home", root, "web", "--port", "0", "--no-open"},
		Env:  []string{"DSH_HOME=" + root},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var took time.Duration
	err = procwait.Poll(ctx, func() bool {
		if launchLink.MatchString(control.ReplaceAllString(h.Stderr.String(), "")) {
			took = time.Since(start)
			return true
		}
		return false
	})
	stop := h.Stop()
	if err != nil || took == 0 {
		return 0, fmt.Errorf("no launch link (%v, stop %v):\n%s", err, stop, control.ReplaceAllString(h.Stderr.String(), ""))
	}
	return took, nil
}
