package composer

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"html/template"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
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

var elementView = ui.Register[ui.SafeHTML]("composer/element", template.Must(ui.Template("composer.element").Parse(
	`{{define "composer/element"}}{{.HTML}}{{end}}`)))
