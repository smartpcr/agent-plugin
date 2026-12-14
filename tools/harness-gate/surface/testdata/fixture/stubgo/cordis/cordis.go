// Package cordis stubs the catalogue's Define.
package cordis

type Context struct{}

type Component struct{ Name string }

func Define[C any](name string, apply func(ctx *Context, config C) error) *Component {
	var c C
	_ = apply(&Context{}, c)
	return &Component{Name: name}
}
