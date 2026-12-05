package composer

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"html/template"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/vendor"
)

// Tag is the composer island's element (ui-chat.md §6.1): an unframed island
// (C68) whose fallback is the plain form.
const Tag = "dsh-composer"

//go:embed composer.js
var module []byte

// ModulePath is where composer.module serves the island's module: named by
// its hash, so it is cached for good and a new build is a new URL.
var ModulePath = func() string {
	sum := sha256.Sum256(module)
	return "/ui/composer/" + hex.EncodeToString(sum[:8]) + "-composer.js"
}()

// Module is the island's module bytes, for a test that serves or checks them.
func Module() []byte { return bytes.Clone(module) }

// Libraries are the vendored modules the island imports (ui/vendor's Lexical
// family), as host.web scripts named by package, so they join the page's
// import map and its policy with the island.
func Libraries() []web.Script {
	var out []web.Script
	for _, m := range vendor.Family(vendor.FamilyLexical) {
		out = append(out, web.Script{Specifier: m.Specifier, URL: m.URL, Integrity: m.Integrity, Library: true})
	}
	return out
}

func serveModule(*web.Request) web.Response {
	return web.Bytes("text/javascript; charset=utf-8", bytes.NewReader(module), web.CacheControl("public, max-age=31536000, immutable"))
}

// Island is <dsh-composer>: the module at ModulePath, drawn around the form
// its scope's Data holds (a Form).
func Island() shell.Island {
	return shell.Island{
		Tag:    Tag,
		Module: shell.Module{URL: ModulePath, Integrity: ui.Integrity(module)},
		Fallback: func(_ context.Context, rq ui.Req, sc shell.Scope) (ui.SafeHTML, error) {
			f, ok := sc.Data.(Form)
			if !ok {
				return ui.SafeHTML{}, fmt.Errorf("composer: island scope holds %T, want a composer.Form", sc.Data)
			}
			return formView.HTML(rq, f)
		},
	}
}

// Element is f drawn inside the composer island of sh, or nothing when the
// island is not registered there.
func Element(ctx context.Context, sh shell.Shell, env ui.Req, f Form) ui.SafeHTML {
	return sh.RenderIsland(ctx, env, Tag, shell.Scope{Session: string(f.Session), Data: f})
}

// Seat is the composer's place beneath a session page's view (shell.RegionMain),
// after the interaction region: the request's principal's draft of the page's
// session drawn as Element. A page of no session draws none.
func Seat(s *Store, status Status, controls Controls, sh shell.Shell) shell.Contribution {
	return shell.Contribution{Region: shell.RegionMain, ID: Name, Order: 20,
		Render: func(ctx context.Context, rq ui.Req, sc shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
			if sc.Session == "" {
				return ui.SafeHTML{}, nil
			}
			who := access.Principal{Kind: rq.Principal.Kind, ID: rq.Principal.ID}
			f, err := formOf(ctx, s, status, who, rq.FormToken, session.ID(sc.Session))
			if err != nil {
				return ui.SafeHTML{}, err
			}
			f.Controls = controls.draw(ctx, rq, f)
			return Element(ctx, sh, rq, f), nil
		}}
}

// element is an answer that is the island alone; El is drawn by the shell.
type element struct{ El ui.SafeHTML }

var elementView = ui.Register[element]("composer/element", template.Must(ui.Template("composer.element").Parse(
	`{{define "composer/element"}}{{.El.HTML}}{{end}}`)))
