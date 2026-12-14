// Package web stubs the route table.
package web

import "github.com/smartpcr/agent-plugin/src/go/cordis"

type Route struct{ Path string }

type Routes struct{ list []Route }

func (r *Routes) Handle(owner *cordis.Context, decls ...Route) error {
	r.list = append(r.list, decls...)
	return nil
}
