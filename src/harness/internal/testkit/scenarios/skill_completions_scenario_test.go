//go:build scenario

package scenarios

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"
	"time"
)

// TestSkillCompletionsOverLoopback closes H-6 on the product (step 25.8;
// DH-D-API-5, DH-D-CONTEXT-9).
//
// Given dsh web, built from this checkout, on a scratch home whose ~/.agents
// root is an empty temporary directory, and a workspace (a git root) holding
// the project skills review and lint and a .agents skill refactor,
// When the signed-in client asks a session of that workspace for
// completions/skill?q=re over loopback,
// Then the list is review and refactor, each marked with the project source
// class, without the not-available-yet notice, and lint is not offered.
// Cleanup: the host stops and the scratch directories are removed.
func TestSkillCompletionsOverLoopback(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	// A short home: the control socket's path must fit a Unix socket address.
	root, err := os.MkdirTemp("", "dshk-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	home := filepath.Join(root, "home")
	agents := t.TempDir()
	layer := s19NoOpen + "- id: skill.filesystem\n  name: skill.filesystem\n  merge:\n    agentsHome: '" + agents + "'\n"
	h := startDshOnTerminal(t, []string{"DSH_HOME=" + home}, dshBinary(t), "--home", home, "--layer", writeLayer(t, layer), "web")
	// Registered after the home's removal, so it runs first: the host stops
	// before its home is removed.
	t.Cleanup(func() { _ = terminate(t, h); h.await(time.Minute) })
	c := storageSignIn(t, ctx, storageLaunchLink(t, h, 2*time.Minute))

	dir := filepath.Join(t.TempDir(), "workspace")
	for path, text := range map[string]string{
		filepath.Join(dir, ".git", "HEAD"):                         "ref: refs/heads/main\n",
		filepath.Join(dir, ".dsh", "skills", "review", "SKILL.md"): "---\ndescription: review a change\n---\nreview\n",
		filepath.Join(dir, ".dsh", "skills", "lint.md"):            "---\ndescription: lint\n---\nlint\n",
		filepath.Join(dir, ".agents", "skills", "refactor.md"):     "---\ndescription: refactor\n---\nrefactor\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var ws struct {
		ID string `json:"id"`
	}
	s19JSON(t, c, "/workspaces", url.Values{"path": {dir}}, &ws)
	var created struct {
		Session string `json:"session"`
	}
	s19JSON(t, c, "/sessions", url.Values{"workspace": {ws.ID}, "requestId": {"skill-completions"}}, &created)

	code, body := c.send(http.MethodGet, "/sessions/"+url.PathEscape(created.Session)+"/completions/skill?q=re", nil, "text/html")
	items := regexp.MustCompile(`<li[^>]*>[^<]*</li>`).FindAllString(string(body), -1)
	want := []string{`<li data-source="project">refactor</li>`, `<li data-source="project">review</li>`}
	if code != http.StatusOK || regexp.MustCompile(`data-notice`).Match(body) || !slices.Equal(items, want) {
		t.Fatalf("completions/skill?q=re answered %d %s; items %q, want %q", code, body, items, want)
	}
}
