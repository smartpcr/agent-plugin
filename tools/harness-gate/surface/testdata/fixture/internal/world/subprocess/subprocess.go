// Package subprocess stubs the program lookups and Spec.
package subprocess

type Env []string

type Program struct{ Path string }

type Spec struct {
	Argv []string
	Dir  string
}

func Lookup(name string, env Env) (string, error) { return "/usr/bin/" + name, nil }

func LookupProgram(name string, env Env) (Program, error) {
	return Program{Path: "/usr/bin/" + name}, nil
}

func Run(s Spec) error { return nil }
