package builtin

import (
	"reflect"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/sessionshare"
)

// sessionShare is the read-only live session share (C228), experimental and off by
// default (bundles/optional.yml). It is listed with the pages it contributes to
// until the x family is on this branch: that family is its place.
func sessionShare() catalog.Item {
	return catalog.Item{Name: sessionshare.Name, Component: sessionshare.Component, Config: reflect.TypeFor[sessionshare.Config](), Provides: []string{sessionshare.Key.Name()}}
}
