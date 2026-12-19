// Package fake declares a vendor sign-in component: planted (rule 9).
package fake

import "github.com/smartpcr/agent-plugin/src/go/cordis"

type config struct{}

var Component = cordis.Define("llm.fake-signin", func(*cordis.Context, config) error { return nil })
