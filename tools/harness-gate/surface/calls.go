package surface

import (
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

// Calls returns the call graph as named edges, sorted and without duplicates or
// self-edges, every function named as Name names it.
//
// Every edge of the VTA graph between two functions of the module is emitted;
// VTA's type flow runs over the whole program, so an interface value or a
// function value that travels through a library (a cordis-injected service, an
// Applier in slices.Clone) still yields the direct edge to what it reaches.
// The graph is context-insensitive, so a library function shared by many
// callers (sync.Once.Do, fmt.Sprintf, http.Handler) would join every caller to
// every callback any package hands it; the edges into and out of a library are
// therefore folded per call site instead: a module function that passes a
// value to a call of a function outside the module gets an edge to each module
// function the library may call on its behalf through that value (flow.go).
func (p *Program) Calls() []Call {
	calls, _ := p.calls((*flow).callbacks)
	return calls
}

// calls is Calls with trace following each value handed to a library: callbacks,
// or the direct trace the tests compare it with. It returns the flow used too.
func (p *Program) calls(trace func(f *flow, from *ssa.Function, v ssa.Value, seen map[callback]bool)) ([]Call, *flow) {
	seen := map[Call]bool{}
	var calls []Call
	add := func(from, to *ssa.Function) {
		c := Call{From: Name(from), To: Name(to)}
		if c.From != "" && c.To != "" && c.From != c.To && !seen[c] {
			seen[c] = true
			calls = append(calls, c)
		}
	}
	f := p.newFlow(add)
	for fn, n := range p.Graph.Nodes {
		if fn == nil || !p.inModule(fn) {
			continue
		}
		external := map[ssa.CallInstruction]bool{}
		for _, e := range n.Out {
			if importInit(fn, e.Callee.Func) {
				continue
			}
			if p.inModule(e.Callee.Func) {
				add(fn, e.Callee.Func)
			} else if e.Site != nil {
				external[e.Site] = true
			}
		}
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				call, ok := instr.(ssa.CallInstruction)
				if !ok {
					continue
				}
				c := call.Common()
				if callee := c.StaticCallee(); callee != nil && p.inModule(callee) {
					continue
				} else if callee == nil && !external[call] {
					continue
				}
				if c.IsInvoke() {
					trace(f, fn, c.Value, map[callback]bool{})
				}
				for _, arg := range c.Args {
					trace(f, fn, arg, map[callback]bool{})
				}
			}
		}
	}
	slices.SortFunc(calls, func(a, b Call) int {
		if c := strings.Compare(a.From, b.From); c != 0 {
			return c
		}
		return strings.Compare(a.To, b.To)
	})
	return calls, f
}

func (p *Program) inModule(fn *ssa.Function) bool {
	path := packagePath(fn)
	return path == p.Module || strings.HasPrefix(path, p.Module+"/")
}

// importInit reports an import-initialisation edge: the synthetic initialiser
// of one package calling that of a package it imports. The program runs it
// once at startup, never on behalf of a caller of the importing package, so a
// path through it would make a tool package reach whatever its imports do
// while initialising. The initialiser's own edges (package variables, init
// functions) stay.
func importInit(from, to *ssa.Function) bool {
	initialiser := func(fn *ssa.Function) bool {
		return fn != nil && fn.Parent() == nil && fn.Name() == "init" && fn.Synthetic != ""
	}
	return initialiser(from) && initialiser(to) && from.Pkg != to.Pkg
}

// funcValue is the module function v holds when v is a function, a closure or
// a method value of the module, through conversions (http.HandlerFunc(f)).
func (p *Program) funcValue(v ssa.Value) *ssa.Function {
	for {
		switch x := v.(type) {
		case *ssa.ChangeType:
			v = x.X
			continue
		case *ssa.MakeInterface:
			v = x.X
			continue
		case *ssa.MakeClosure:
			v = x.Fn
			continue
		case *ssa.Function:
			if p.inModule(x) {
				return x
			}
		}
		return nil
	}
}

// stores returns the values stored to a, directly or through the free variable
// of a closure that binds it.
func stores(a *ssa.Alloc) []ssa.Value {
	var out []ssa.Value
	var visit func(addr ssa.Value)
	visit = func(addr ssa.Value) {
		for _, r := range *addr.Referrers() {
			switch r := r.(type) {
			case *ssa.Store:
				if r.Addr == addr {
					out = append(out, r.Val)
				}
			case *ssa.MakeClosure:
				for i, b := range r.Bindings {
					if b == addr {
						visit(r.Fn.(*ssa.Function).FreeVars[i])
					}
				}
			}
		}
	}
	visit(a)
	return out
}

// Name names fn as archtest.Call does: "import/path.Func" or
// "import/path.Type.Method", with no pointer star or type arguments; a bound or
// thunk wrapper is named by its method and a generic instance by its generic
// function. A closure keeps its own node (P-17): its $N suffix after its
// enclosing named function ("import/path.Func$1", nested "Func$1$1", a
// package-level closure "init$1"), never merged into the enclosing function,
// because a shared node would let a path enter through a stored callback and
// leave through the enclosing function's own body. It returns "" for a function
// of no package (a synthetic wrapper of a builtin or an interface method stub).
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
