// Package fake declares a vendor sign-in component: planted (rule 9), and a
// credential kind of its own.
package fake

import (
	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/account"
)

const KindFake account.Kind = "fake-token"

type config struct{}

var Component = cordis.Define("llm.fake-signin", func(*cordis.Context, config) error { return nil })
