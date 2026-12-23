package settingspage_test

import (
	"context"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/settingspage"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// recorded is the config service with its write replaced: Apply decides as the
// service does, through Candidate, and records an accepted edit instead of
// writing it.
type recorded struct {
	*config.Service
	accepted []config.Edit
}

func (r *recorded) Apply(_ context.Context, e config.Edit) (string, error) {
	next, err := r.Candidate(e)
	if err != nil {
		return "", err
	}
	r.accepted = append(r.accepted, e)
	return next.Revision, nil
}

// TestPreviewApplyRevisionDecision is M5-TC-45's decision in memory: a preview
// answers with the revision it read, the apply it signed is accepted once at that
// revision, and after the layers change the same apply and a new preview at the
// old revision are both 409, as config.Service.Apply itself refuses the edit.
func TestPreviewApplyRevisionDecision(t *testing.T) {
	// Nothing can be created below the null device: a write would fail the test.
	root := filepath.Join(os.DevNull, "home")
	def := profile.Definition{Name: "probe"}
	file := profile.LayerPath(root, def.Name)
	files := map[string]string{file: layerText}
	read := func(path string) ([]byte, error) {
		if s, ok := files[path]; ok {
			return []byte(s), nil
		}
		return nil, &fs.PathError{Op: "read", Path: path, Err: fs.ErrNotExist}
	}
	var items []catalog.Item
	for _, name := range []string{"x.probe", "x.other"} {
		items = append(items, catalog.Item{Name: name, Config: reflect.TypeFor[probeConfig](),
			Component: cordis.Define(name, func(*cordis.Context, probeConfig) error { return nil })})
	}
	cat, err := catalog.Build(items)
	if err != nil {
		t.Fatal(err)
	}
	cs, err := config.NewService(config.ServiceOptions{
		Stack: func(read config.ReadFile) ([]loader.Layer, []loader.Issue, error) {
			return profile.Stack(def, profile.Sources{Home: root, Read: profile.ReadFile(read)})
		},
		Catalog: cat,
		Read:    read,
		Guard:   func(_ string, fn func() error) error { return fn() },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cs.Close)
	rec := &recorded{Service: cs}

	const origin = "http://dsh.test"
	who := &peer{access.OwnerPrincipal()}
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return origin },
		Peer: func(*http.Request) (listen.Peer, bool) { return who, true }})
	tree := cordis.New()
	tree.Loggers().ClearExporters()
	t.Cleanup(tree.Dispose)
	fiber, err := tree.Apply("routes", func(ctx *cordis.Context) error {
		_, err := routes.Handle(ctx, settingspage.Routes(settingspage.Deps{
			Config: func() (settingspage.Config, bool) { return rec, true },
			Cards:  func() []settingspage.Card { return []settingspage.Card{probeCard} },
		})...)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := fiber.Wait(); err != nil {
		t.Fatal(err)
	}
	post := func(step string, form url.Values) (int, string) {
		form.Set(web.TokenField, who.FormToken())
		req := httptest.NewRequest(http.MethodPost, origin+"/settings/probe/"+step, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", origin)
		req.Header.Set("HX-Request", "true")
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, req)
		return w.Code, w.Body.String()
	}

	a := cs.Revision()
	code, shown := post("preview", level(a, "debug"))
	if code != http.StatusOK || !strings.Contains(shown, fmt.Sprintf(`name="revision" value="%s"`, a)) {
		t.Fatalf("preview at %s: %d %s", a, code, shown)
	}
	if code, body := post("apply", confirmed(t, level(a, "debug"), shown)); code != http.StatusOK {
		t.Fatalf("apply at the previewed revision: %d %s", code, body)
	}
	if len(rec.accepted) != 1 || rec.accepted[0].Revision != a {
		t.Fatalf("accepted %+v, want the one edit at %s", rec.accepted, a)
	}

	files[file] = strings.Replace(layerText, "port: 1", "port: 2", 1)
	for step, form := range map[string]url.Values{
		"apply":   confirmed(t, level(a, "debug"), shown),
		"preview": level(a, "debug"),
	} {
		if code, body := post(step, form); code != http.StatusConflict || !strings.Contains(body, web.CodeSettingsConflict) {
			t.Errorf("%s after the layers changed: %d %s, want 409 %s", step, code, body, web.CodeSettingsConflict)
		}
	}
	if _, err := cs.Apply(context.Background(), rec.accepted[0]); !herr.Has(err, config.ReasonStale) {
		t.Errorf("config.Service.Apply of the accepted edit after the change: %v, want %s", err, config.ReasonStale)
	}
	if len(rec.accepted) != 1 {
		t.Errorf("%d edits accepted, want one", len(rec.accepted))
	}
}
