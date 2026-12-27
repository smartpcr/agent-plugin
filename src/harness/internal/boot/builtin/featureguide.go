package builtin

import (
	"reflect"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/featureguide"
)

// FeatureGuide is the x family's optional-features skill provider
// (x.feature-guide, DH-D-XMISC-5, C233), inserted by bundles/x.feature-guide.yml.
// Sets lists it with X's items.
func FeatureGuide() []catalog.Item {
	return []catalog.Item{
		{Name: featureguide.Name, Component: featureguide.Component, Config: reflect.TypeFor[featureguide.Config]()},
	}
}
