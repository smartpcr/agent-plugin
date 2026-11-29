package shell_test

import (
	"context"
	"errors"
	"html/template"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/sessions"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

type owner struct{}

func (owner) ID() string                  { return "p1" }
func (owner) Principal() access.Principal { return access.OwnerPrincipal() }
func (owner) Context() context.Context    { return context.Background() }
func (owner) FormToken() string           { return "form-p1" }

var landmarks = []string{"notices", "nav", "header", "main", "aside", "dialogs", "announce", "ui-state", "ui-keys"}

// GET / for the owner, through the S19 route and the shell's layout, is one
// complete document that works without script, in en and in zh; the htmx variant
// is #main's content alone (TC-08g, M3-C-4).
//
//dsh:test DH-T-UICORE-8, DH-T-UICORE-9, DH-T-UICORE-10, DH-T-UICORE-11, DH-T-UICORE-12, DH-T-UICORE-13
func TestPageGoldens(t *testing.T) {
	q := query.New(memstore.New())
	routes := web.New(web.Config{}, web.Options{Resolver: access.Stores{Sessions: q},
		Peer: func(*http.Request) (listen.Peer, bool) { return owner{}, true }})
	f, err := testkit.Tree(t).Apply("routes", func(ctx *cordis.Context) error {
		_, err := routes.Handle(ctx, sessions.Routes(sessions.Deps{Query: func() (*query.Service, bool) { return q, true }})...)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Wait(); err != nil {
		t.Fatal(err)
	}
	routes.SetLayout(shell.New(shell.WithTabIDs(func() string { return "tab-golden" })).Render)
	for _, lang := range []string{"en", "zh"} {
		for _, partial := range []bool{false, true} {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Header.Set("Accept-Language", lang)
			name := "page-" + lang
			if partial {
				req.Header.Set("HX-Request", "true")
				name = "partial-" + lang
			}
			rec := httptest.NewRecorder()
			routes.ServeHTTP(rec, req)
			body := rec.Body.String()
			if rec.Code != http.StatusOK {
				t.Fatalf("%s: %d %s", name, rec.Code, body)
			}
			golden.Assert(t, name, body)
			if strings.Contains(body, "<script") || strings.Contains(body, "<style") {
				t.Errorf("%s holds inline script or style", name)
			}
			for _, id := range landmarks {
				want := 1
				if partial {
					want = 0
				}
				if n := strings.Count(body, `id="`+id+`"`); n != want {
					t.Errorf("%s: landmark #%s appears %d times, want %d", name, id, n, want)
				}
			}
			if !partial && (!strings.Contains(body, `hx-headers="{&#34;X-DSH-Token&#34;:&#34;form-p1&#34;,&#34;X-Dsh-Tab&#34;:&#34;tab-golden&#34;}"`) ||
				!strings.Contains(body, `<html lang="`+lang+`"`)) {
				t.Errorf("%s does not carry its tab and token in hx-headers or its language:\n%s", name, body)
			}
		}
	}
}

// The four region kinds draw their contributions as ui-core.md §6.1 says, a
// failing contribution leaves the rest of the region whole, and Contribute
// refuses what a region cannot hold.
func TestRegionsRender(t *testing.T) {
	root, s := testkit.Tree(t), shell.New()
	text := func(v string) func(context.Context, ui.Req, shell.Scope, ui.SafeHTML) (ui.SafeHTML, error) {
		return func(_ context.Context, rq ui.Req, sc shell.Scope, inner ui.SafeHTML) (ui.SafeHTML, error) {
			return ui.Join(mark(v+"("), inner, mark(")")), nil
		}
	}
	failing := func(context.Context, ui.Req, shell.Scope, ui.SafeHTML) (ui.SafeHTML, error) {
		return ui.SafeHTML{}, errors.New("boom")
	}
	bad := []shell.Contribution{
		{Region: "one", ID: "x", Phase: "late"},
		{Region: "list", ID: "x", Match: func(ui.Req, shell.Scope) bool { return true }},
		{Region: "keyed", ID: "x"},
	}
	f, err := root.Apply("owner", func(c *cordis.Context) error {
		for _, r := range []shell.Region{{Name: "one", Kind: shell.One, Phases: []string{"override", "default"}},
			{Name: "list", Kind: shell.List}, {Name: "keyed", Kind: shell.Keyed}, {Name: "wrap", Kind: shell.Wrap}} {
			if err := s.Declare(c, r); err != nil {
				return err
			}
		}
		for _, b := range bad {
			if s.Contribute(c, b) == nil {
				t.Errorf("%+v was admitted", b)
			}
		}
		return errors.Join(
			s.Contribute(c, shell.Contribution{Region: "one", ID: "default", Phase: "default", Render: text("default")}),
			s.Contribute(c, shell.Contribution{Region: "one", ID: "late", Phase: "override", Priority: 2, Render: text("late")}),
			s.Contribute(c, shell.Contribution{Region: "one", ID: "early", Phase: "override", Priority: 1, Render: text("early"),
				Match: func(_ ui.Req, sc shell.Scope) bool { return sc.Session == "s1" }}),
			s.Contribute(c, shell.Contribution{Region: "list", ID: "b", Order: 2, Render: text("b")}),
			s.Contribute(c, shell.Contribution{Region: "list", ID: "a", Order: 1, Render: text("a")}),
			s.Contribute(c, shell.Contribution{Region: "list", ID: "c", Order: 3, Render: failing}),
			s.Contribute(c, shell.Contribution{Region: "keyed", ID: "k1", Key: "k1", Render: text("k1")}),
			s.Contribute(c, shell.Contribution{Region: "keyed", ID: "k2", Key: "k2", Render: text("k2")}),
			s.Contribute(c, shell.Contribution{Region: "wrap", ID: "inner", Order: 2, Render: text("inner")}),
			s.Contribute(c, shell.Contribution{Region: "wrap", ID: "outer", Order: 1, Render: text("outer")}),
			s.Contribute(c, shell.Contribution{Region: "wrap", ID: "broken", Order: 3, Render: failing}),
		)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Wait(); err != nil {
		t.Fatal(err)
	}
	draw := func(name string, sc shell.Scope) string {
		return s.RenderRegion(context.Background(), ui.Req{}, name, sc, mark("owner")).String()
	}
	for _, c := range []struct {
		name string
		sc   shell.Scope
		want string
	}{
		{"one", shell.Scope{Session: "s1"}, "early()"},
		{"one", shell.Scope{}, "late()"},
		{"list", shell.Scope{}, `a()b()<div class="unavailable" data-contribution="c">`},
		{"keyed", shell.Scope{Key: "k2"}, "k2()"},
		{"keyed", shell.Scope{Key: "k3"}, ""},
		{"wrap", shell.Scope{}, "outer(inner(owner))"},
		{"undeclared", shell.Scope{}, ""},
	} {
		if got := draw(c.name, c.sc); !strings.HasPrefix(got, c.want) || (c.want == "" && got != "") {
			t.Errorf("%s %+v: %q, want %q", c.name, c.sc, got, c.want)
		}
	}
}

// A partial request gets p.Main alone.
func TestRenderPartial(t *testing.T) {
	var b strings.Builder
	p := shell.Page{Title: "T", Main: mark("<p>main</p>")}
	if err := shell.New().Render(context.Background(), &b, ui.Req{Partial: true}, p); err != nil || b.String() != "<p>main</p>" {
		t.Fatalf("partial: %q, %v", b.String(), err)
	}
}

var markView = ui.Register[template.HTML]("shell.test.mark",
	template.Must(ui.Template("shell.test").Parse(`{{define "shell.test.mark"}}{{.}}{{end}}`)))

// mark is v as trusted HTML through a registered view: the test's strings are
// markup it writes itself.
func mark(v string) ui.SafeHTML {
	h, err := markView.HTML(ui.Req{}, template.HTML(v))
	if err != nil {
		panic(err)
	}
	return h
}
