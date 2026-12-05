//go:build testhook

package builtin

import (
	"context"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/menu"
)

// TestMenusName is the catalogue name of the testhook context-menu fixture of
// DH-E-UIKIT-4 (ui-kit.md): two contributions to the "session" menu, a fast
// one (TestMenusFast) whose item archives the session and a slow one
// (TestMenusSlow) that sleeps past the registry's resolve timeout, so the menu
// is drawn without it and names it omitted. No release build carries the tag.
const TestMenusName = "ui.testkit-menus"

// TestMenusFast and TestMenusSlow are the contributions' ids; TestMenusItem
// is the fast contribution's item.
const (
	TestMenusFast = "testkit-fast"
	TestMenusSlow = "testkit-slow"
	TestMenusItem = "testkit-archive"
)

var testMenus = cordis.Define(TestMenusName, func(ctx *cordis.Context, _ struct{}) error {
	reg, err := menu.RegistryKey.Get(ctx)
	if err != nil {
		return err
	}
	if err := reg.Register(ctx, menu.Contribution{ID: TestMenusFast, Kind: "session", Order: 1,
		Resolve: func(_ context.Context, _ access.Principal, t menu.Target) ([]menu.Item, error) {
			return []menu.Item{{ID: TestMenusItem, Label: kit.Verbatim("testkit archive"),
				Do: &kit.Request{Route: "session.archive", Path: "/sessions/" + string(t.Session) + "/archive", Token: t.Token, Swap: "none"}}}, nil
		}}); err != nil {
		return err
	}
	return reg.Register(ctx, menu.Contribution{ID: TestMenusSlow, Kind: "session", Order: 2,
		Resolve: func(c context.Context, _ access.Principal, _ menu.Target) ([]menu.Item, error) {
			select {
			case <-c.Done():
			case <-time.After(3 * menu.DefaultResolveTimeout):
			}
			return []menu.Item{{ID: "testkit-late", Label: kit.Verbatim("testkit late")}}, nil
		}})
}, cordis.WithInject(menu.RegistryKey.Name()))

func init() {
	extra = append(extra, catalog.Item{Name: TestMenusName, Component: testMenus})
}
