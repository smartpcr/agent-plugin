//go:build scenario

package web

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/session/store/sqlite opens the home's database before the host starts
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/storage/home names the seeded home
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/storage/workspace registers the workspace the form offers
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
)

// laneImported is a session of the importer's golden: what the workspace shows.
type laneImported struct {
	id, title string
	last      time.Time
}

var (
	laneGoldenSession = regexp.MustCompile(`^session (ses_[0-9a-f]+) `)
	laneGoldenTitle   = regexp.MustCompile(`"type":"session/title".*\\"title\\":\\"([^"\\]+)\\"`)
)

// laneChatGolden reads the sessions of testdata/chatimport.golden.
func laneChatGolden(t *testing.T, file string) []laneImported {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var out []laneImported
	for line := range strings.Lines(string(data)) {
		if m := laneGoldenSession.FindStringSubmatch(line); m != nil {
			out = append(out, laneImported{id: m[1]})
			continue
		}
		var rec struct{ Time int64 }
		if err := json.Unmarshal([]byte(line), &rec); err != nil || len(out) == 0 {
			t.Fatalf("%s: unexpected line %q (%v)", file, line, err)
		}
		s := &out[len(out)-1]
		s.last = time.UnixMilli(rec.Time)
		if m := laneGoldenTitle.FindStringSubmatch(line); m != nil {
			s.title = m[1]
		}
	}
	return out
}

// TestLaneChatImportForm is Stage 9.7's browser part (P-284): on the real dsh
// web the owner opens the import page from the navigation, chooses an export and
// a workspace and submits. The status region shows the count, the workspace
// lists the sessions with the golden's titles and dates, and the same upload
// again reports every conversation as imported before.
func TestLaneChatImportForm(t *testing.T) {
	testdata := filepath.Join("..", "..", "x", "chatimport", "testdata")
	want := laneChatGolden(t, filepath.Join(testdata, "chatimport.golden"))
	var export bytes.Buffer
	z := zip.NewWriter(&export)
	if err := z.AddFS(os.DirFS(filepath.Join(testdata, "export"))); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}

	bundle, err := os.ReadFile(filepath.Join("..", "..", "boot", "profile", "bundles", "x.chat-import.yml"))
	if err != nil {
		t.Fatal(err)
	}

	var ws workspace.Workspace
	r := startLaneSeeded(t, "", func(t *testing.T, root, wd string) {
		// The shipped bundle, turned on in the user layer as a user does.
		temphome.UserLayer(t, root, string(bundle)+"- id: x.chat-import\n  disabled: false\n")
		ctx := context.Background()
		st, err := sqlite.OpenHome(ctx, home.New(root))
		if err != nil {
			t.Fatalf("open storage.db: %v", err)
		}
		defer func() {
			if err := st.Close(ctx); err != nil {
				t.Errorf("close storage.db: %v", err)
			}
		}()
		reg, err := workspace.Open(ctx, st)
		if err != nil {
			t.Fatal(err)
		}
		if ws, err = reg.Add(ctx, wd); err != nil {
			t.Fatal(err)
		}
	})
	if err := r.b.Viewport(1440, 900); err != nil {
		t.Fatal(err)
	}
	r.open(t)
	if err := r.b.Click("#chat-import-open"); err != nil {
		t.Fatalf("open the import page: %v", err)
	}
	r.waitFor(t, "the import form", laneReady+`document.querySelector('#chat-import-status')?.dataset.state === ''`)

	submit := func() {
		t.Helper()
		// The mark is lost when a submit loads a page instead of the region.
		if ok, err := scenario.Eval[bool](r.b, `(() => {
  window.laneImport = true;
  const f = document.querySelector('#chat-import-form'), d = new DataTransfer();
  const bytes = Uint8Array.from(atob('`+base64.StdEncoding.EncodeToString(export.Bytes())+`'), (c) => c.charCodeAt(0));
  d.items.add(new File([bytes], 'export.zip', { type: 'application/zip' }));
  f.elements.file.files = d.files;
  f.elements.workspace.value = '`+ws.ID+`';
  return f.elements.workspace.value === '`+ws.ID+`' && f.elements.file.files.length === 1;
})()`); err != nil || !ok {
			t.Fatalf("fill the form: %t, %v", ok, err)
		}
		if err := r.b.Click("#chat-import-form button[type=submit]"); err != nil {
			t.Fatalf("submit: %v", err)
		}
	}
	region := func(text string) string {
		return `(() => { const s = document.querySelector('#chat-import-status'); return window.laneImport && s?.dataset.state === 'done' && s.innerText.includes('` + text + `'); })()`
	}
	submit()
	r.waitFor(t, "the result of the import", region("Conversations imported: 3"))

	r.open(t)
	for _, s := range want {
		title, _ := json.Marshal(s.title)
		r.waitFor(t, "session "+s.id+" in the workspace", `(() => {
  const a = document.querySelector('#ws-`+ws.ID+` .nav-row a[href="/sessions/`+s.id+`"]');
  return a && (`+string(title)+` === '' || a.innerText.trim() === `+string(title)+`);
})()`)
	}
	listed, err := scenario.Eval[string](r.b, `fetch('/sessions?limit=100', {headers: {Accept: 'application/json'}, credentials: 'same-origin'}).then((r) => r.text())`)
	if err != nil {
		t.Fatal(err)
	}
	var page struct {
		Sessions []struct {
			ID, Workspace string
			LastEventAt   time.Time
		}
	}
	if err := json.Unmarshal([]byte(listed), &page); err != nil {
		t.Fatalf("GET /sessions answers %s: %v", listed, err)
	}
	for _, s := range want {
		found := false
		for _, l := range page.Sessions {
			if l.ID == s.id {
				found = l.Workspace == ws.ID && l.LastEventAt.Equal(s.last)
			}
		}
		if !found {
			t.Errorf("no session %s of %s in workspace %s: %s", s.id, s.last.UTC(), ws.ID, listed)
		}
	}

	if err := r.b.Click("#chat-import-open"); err != nil {
		t.Fatalf("open the import page again: %v", err)
	}
	r.waitFor(t, "the last result", laneReady+`document.querySelector('#chat-import-status')?.dataset.state === 'done'`)
	submit()
	r.waitFor(t, "the result of the second import", region("Conversations already imported before: 3"))
}
