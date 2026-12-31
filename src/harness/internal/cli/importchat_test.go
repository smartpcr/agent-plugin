package cli

import (
	"archive/zip"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
)

// chatExport is the committed synthetic export of x/chatimport.
func chatExport(t *testing.T) string {
	t.Helper()
	p, err := filepath.Abs(filepath.Join("..", "x", "chatimport", "testdata", "export"))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// newWorkspace registers a folder in the home at root and is its id.
func newWorkspace(t *testing.T, root string) string {
	t.Helper()
	ctx := context.Background()
	if err := home.Ensure(home.New(root)); err != nil {
		t.Fatal(err)
	}
	s, err := sqlite.OpenHome(ctx, home.New(root))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(ctx)
	reg, err := workspace.Open(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := reg.Add(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return ws.ID
}

// dsh import chat stores the export's conversations as sessions of the workspace;
// run again it stores nothing. A dry run needs no workspace, writes nothing and
// says which conversations are new.
func TestImportChat(t *testing.T) {
	root := t.TempDir()
	r := adminRun(t, "", "--home", root, "import", "chat", chatExport(t), "--dry-run")
	if r.status != output.OK || strings.Count(r.stdout, "would import ") != 3 || !strings.Contains(r.stdout, "Tides in Lisbon") {
		t.Fatalf("dry run on an empty home: %+v", r)
	}
	if traceLine(t, r.stderr) != readTrace {
		t.Errorf("dry run trace = %q, want the read-only tree %s", traceLine(t, r.stderr), readTrace)
	}
	if left, err := os.ReadDir(root); err != nil || len(left) != 0 {
		t.Fatalf("the dry run left %v, %v", left, err)
	}
	ws := newWorkspace(t, root)
	r = adminRun(t, "", "--home", root, "import", "chat", chatExport(t), "--workspace", ws)
	if r.status != output.OK || strings.Count(r.stdout, "imported ses_") != 3 {
		t.Fatalf("import: %+v", r)
	}
	id := strings.TrimPrefix(strings.SplitN(r.stdout, "\n", 2)[0], "imported ")
	if r := adminRun(t, "", "--home", root, "session", "show", id); r.status != output.OK {
		t.Fatalf("session show %s: %+v", id, r)
	}
	before := upstreamDump(t, root)
	if r = adminRun(t, "", "--home", root, "import", "chat", chatExport(t), "--workspace", ws); r.status != output.OK || r.stdout != "3 conversations were already imported\n" {
		t.Fatalf("second import: %+v", r)
	}
	if string(upstreamDump(t, root)) != string(before) {
		t.Error("the second import changed the sessions")
	}
	r = adminRun(t, "", "--home", root, "import", "chat", chatExport(t), "--dry-run")
	if r.status != output.OK || strings.Count(r.stdout, "already imported ") != 3 {
		t.Fatalf("dry run after the import: %+v", r)
	}
	r = adminRun(t, "", "--home", root, "import", "chat", chatExport(t), "--workspace", ws, "--copy", "--json")
	var doc importChatDoc
	if err := json.Unmarshal([]byte(r.stdout), &doc); err != nil || r.status != output.OK || doc.Result == nil || len(doc.Result.Sessions) != 3 {
		t.Fatalf("copy (%v): %+v", err, r)
	}
}

// A conversation that cannot be imported is listed and does not fail the import;
// an export that is refused does, and so does a missing or unknown workspace.
func TestImportChatFailures(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	write := func(name, text string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	write("manifest.json", `{"export_format_version":3}`)
	write("chat_session_index.json", `[{"id":"gone","inserted_at":"2025-01-01T00:00:00Z","updated_at":"2025-01-01T00:00:00Z"}]`)
	r := adminRun(t, "", "--home", root, "import", "chat", dir, "--dry-run")
	if r.status != output.OK || !strings.HasPrefix(r.stdout, `skipped "gone": chatimport/missing-entry: `) {
		t.Errorf("a missing conversation: %+v", r)
	}
	write("chat_session_index.json", `[]`)
	if r = adminRun(t, "", "--home", root, "import", "chat", dir, "--dry-run"); r.status != output.OK || r.stdout != "the export holds no conversation\n" {
		t.Errorf("an empty export: %+v", r)
	}

	large := filepath.Join(t.TempDir(), "large.zip")
	f, err := os.Create(large)
	if err != nil {
		t.Fatal(err)
	}
	w := zip.NewWriter(f)
	if _, err := w.CreateRaw(&zip.FileHeader{Name: "manifest.json", UncompressedSize64: 300 << 20}); err != nil {
		t.Fatal(err)
	}
	w.Close()
	f.Close()
	for name, tc := range map[string]struct {
		args   []string
		status int
		stderr string
	}{
		"no workspace":        {[]string{chatExport(t)}, output.Usage, "--workspace is required"},
		"an unknown one":      {[]string{chatExport(t), "--workspace", "ws_none"}, output.Invalid, "workspace/not-found"},
		"no such file":        {[]string{filepath.Join(dir, "none"), "--dry-run"}, output.Invalid, "chatimport/bad-archive"},
		"no ZIP":              {[]string{filepath.Join(dir, "manifest.json"), "--dry-run"}, output.Invalid, "chatimport/bad-archive"},
		"an entry of 300 MiB": {[]string{large, "--dry-run"}, output.Limit, "chatimport/entry-too-large"},
	} {
		t.Run(name, func(t *testing.T) {
			r := adminRun(t, "", append([]string{"--home", root, "import", "chat"}, tc.args...)...)
			if r.status != tc.status || r.stdout != "" || !strings.Contains(r.stderr, tc.stderr) {
				t.Errorf("%+v; want status %d and %s", r, tc.status, tc.stderr)
			}
		})
	}
}
