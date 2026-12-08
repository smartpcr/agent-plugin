package surface

import (
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

// Calls returns the call graph as named edges among the module's own functions,
// sorted and without duplicates or self-edges. A closure is named by the
// function declaring it with its $N suffix ("pkg.Func$1"), a generic instance by
// its generic function, and a bound-method or thunk wrapper by its method, so
// "pkg.Type.Method" names the method whatever the receiver.
//
// VTA's type flow runs over the whole program, so a value that travels through
// a library (a cordis-injected service, an Applier in slices.Clone) still yields
// the direct module edge to the method it reaches. A function outside the module
// is not kept as a step of a path: the graph is context-insensitive, and a
// shared library function (sync.Once.Do, fmt.Sprintf) would join every caller
// to every callback any package hands it. A function value given to a library
// and called back from there is therefore not followed.
func (p *Program) Calls() []Call {
	inModule := func(fn *ssa.Function) bool {
		path := packagePath(fn)
		return path == p.Module || strings.HasPrefix(path, p.Module+"/")
	}
	seen := map[Call]bool{}
	var calls []Call
	for fn, n := range p.Graph.Nodes {
		if fn == nil || !inModule(fn) {
			continue
		}
		from := Name(fn)
		for _, e := range n.Out {
			if !inModule(e.Callee.Func) {
				continue
			}
			c := Call{From: from, To: Name(e.Callee.Func)}
			if c.From != "" && c.To != "" && c.From != c.To && !seen[c] {
				seen[c] = true
				calls = append(calls, c)
			}
		}
	}
	slices.SortFunc(calls, func(a, b Call) int {
		if c := strings.Compare(a.From, b.From); c != 0 {
			return c
		}
		return strings.Compare(a.To, b.To)
	})
	return calls
}

// Name names fn as archtest.Call does: "import/path.Func" or
// "import/path.Type.Method", with no pointer star or type arguments, and a
// closure's $N suffix after its declaring function. It returns "" for a
// function of no package (a synthetic wrapper of a builtin or an interface
// method stub).
func Name(fn *ssa.Function) string {
	var closure string
	if fn.Parent() != nil {
		if i := strings.Index(fn.Name(), "$"); i >= 0 {
			closure = fn.Name()[i:]
		}
	}
	if name := topName(declaring(fn)); name != "" {
		return name + closure
	}
	return ""
}

func topName(fn *ssa.Function) string {
	if obj, ok := fn.Object().(*types.Func); ok && obj.Pkg() != nil {
		name := obj.Name()
		if recv := obj.Type().(*types.Signature).Recv(); recv != nil {
			name = receiverName(recv.Type()) + "." + name
		}
		return obj.Pkg().Path() + "." + name
	}
	if path := packagePath(fn); path != "" {
		return path + "." + fn.Name()
	}
	return ""
}

// declaring returns the function a closure is declared in, and the generic
// function of an instance.
func declaring(fn *ssa.Function) *ssa.Function {
	for fn.Parent() != nil {
		fn = fn.Parent()
	}
	if o := fn.Origin(); o != nil {
		fn = o
	}
	return fn
}

func receiverName(t types.Type) string {
	if ptr, ok := types.Unalias(t).(*types.Pointer); ok {
		t = ptr.Elem()
	}
	switch t := types.Unalias(t).(type) {
	case *types.Named:
		return t.Origin().Obj().Name()
	case *types.Interface:
		return "interface"
	}
	return types.TypeString(t, func(*types.Package) string { return "" })
}

// packagePath is the import path of the package fn belongs to, through its
// declaring function and, for a wrapper, its method; "" when it has none.
func packagePath(fn *ssa.Function) string {
	if fn == nil {
		return ""
	}
	fn = declaring(fn)
	if fn.Pkg != nil {
		return fn.Pkg.Pkg.Path()
	}
	if obj := fn.Object(); obj != nil && obj.Pkg() != nil {
		return obj.Pkg().Path()
	}
	return ""
}
