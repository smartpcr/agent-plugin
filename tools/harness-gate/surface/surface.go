// Package surface reads, from the dsh module's source, what C242 rules 5, 6, 9
// and 10 need beyond the package graph (P-2): the call graph, the gh/glab
// argument vectors, the sign-in and credential registrations, the catalogue
// components and the route registrars. archRulesStep writes the File of each
// build tag as JSON; src/harness/internal/testkit/archcheck merges it with the
// run-time routes and the access table into an archtest.Surface and evaluates
// archtest.SurfaceRules. This module cannot import the dsh module, so the JSON
// field names are the contract.
package surface

import (
	"context"
	"errors"
	"fmt"

	"golang.org/x/tools/go/callgraph"
	"golang.org/x/tools/go/callgraph/cha"
	"golang.org/x/tools/go/callgraph/vta"
	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"
)

// File is archtest.Surface's JSON with the same field names -- Packages, Routes
// and Access are left out (archcheck fills them from the graph, the run-time
// routes and host/access) -- plus Components and Registrars.
type File struct {
	Verbs         []Verb
	Registrations []Registration
	Calls         []Call
	// Components maps each constant cordis.Define name to the package of that
	// call.
	Components map[string]string
	// Registrars are the packages registering routes, each with the catalogue
	// names whose cordis.Define function reaches the registration.
	Registrars []Registrar
}

// Verb is archtest.Verb: an argument vector a package draws for gh or glab.
type Verb struct {
	Package, Program string
	Args             []string
}

// Registration is archtest.Registration.
type Registration struct{ Package, Kind, Name, Path string }

// Call is archtest.Call: an edge of the call graph, each end named
// "import/path.Func" or "import/path.Type.Method".
type Call struct{ From, To string }

// Registrar is a package that registers routes and the catalogue names that
// reach it.
type Registrar struct {
	Package string
	Names   []string
}

// Program is the module loaded for one build tag: its packages with types and
// syntax, their SSA and the call graph.
type Program struct {
	// Module is the module path of the loaded packages.
	Module string
	// Packages are the module's non-test packages.
	Packages []*packages.Package
	SSA      *ssa.Program
	Graph    *callgraph.Graph
}

// Read loads the module in dir built with -tags=tag (env is the go command's
// environment, as for archRulesStep's go list driver) and reads its surface.
func Read(ctx context.Context, dir string, env []string, tag string) (File, error) {
	p, err := Load(ctx, dir, env, tag)
	if err != nil {
		return File{}, err
	}
	return File{Calls: p.Calls()}, nil
}

// Load loads every non-test package of the module in dir with types and syntax,
// builds SSA for it and its dependencies, and the call graph: VTA
// (golang.org/x/tools/go/callgraph/vta) over a CHA seed, so interface calls and
// function values resolve to the functions that flow to them.
func Load(ctx context.Context, dir string, env []string, tag string) (*Program, error) {
	cfg := &packages.Config{
		Context: ctx,
		Dir:     dir,
		Env:     env,
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedImports | packages.NeedDeps |
			packages.NeedTypes | packages.NeedSyntax | packages.NeedTypesInfo | packages.NeedModule,
		BuildFlags: []string{"-tags=" + tag},
	}
	pkgs, err := packages.Load(cfg, "./...")
	if err != nil {
		return nil, fmt.Errorf("surface: loading %s (-tags=%s): %w", dir, tag, err)
	}
	var errs []error
	packages.Visit(pkgs, nil, func(p *packages.Package) {
		for _, e := range p.Errors {
			errs = append(errs, e)
		}
	})
	if len(errs) > 0 {
		return nil, fmt.Errorf("surface: loading %s (-tags=%s): %w", dir, tag, errors.Join(errs...))
	}
	p := &Program{Packages: pkgs}
	for _, pkg := range pkgs {
		if pkg.Module != nil {
			p.Module = pkg.Module.Path
			break
		}
	}
	if p.Module == "" {
		return nil, fmt.Errorf("surface: %s (-tags=%s) holds no package of a module", dir, tag)
	}
	p.SSA, _ = ssautil.AllPackages(pkgs, ssa.InstantiateGenerics)
	p.SSA.Build()
	p.Graph = vta.CallGraph(ssautil.AllFunctions(p.SSA), cha.CallGraph(p.SSA))
	return p, nil
}
