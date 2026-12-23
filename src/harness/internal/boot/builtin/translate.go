package builtin

import (
	"reflect"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/translate"
	translatemodel "github.com/smartpcr/agent-plugin/src/harness/internal/x/translate/model"
	translateview "github.com/smartpcr/agent-plugin/src/harness/internal/x/translate/view"
	translateweb "github.com/smartpcr/agent-plugin/src/harness/internal/x/translate/web"
)

// Translate is the translate family's items (X6, DH-D-XMISC-1..3): the seam, which
// provides translate.Key, the model provider, the web providers (a sender of
// kind translation, DH-ADR-36) and the reasoning view. No shipped layer mounts them; bundles/optional.yml
// lists them for the reasoning-translation bundle (x-recommendations-misc.md §6.2).
func Translate() []catalog.Item {
	return []catalog.Item{
		{Name: translate.Name, Component: translate.Component, Config: reflect.TypeFor[translate.Config](), Provides: []string{translate.Key.Name()}},
		{Name: translatemodel.Name, Component: translatemodel.Component, Config: reflect.TypeFor[translatemodel.Config]()},
		{Name: translateweb.Name, Component: translateweb.Component, Config: reflect.TypeFor[translateweb.Config]()},
		{Name: translateview.Name, Component: translateview.Component, Config: reflect.TypeFor[translateview.Config]()},
	}
}
