package surface

import (
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"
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
// module function value (a function, a closure or a method value) to a call of
// a function outside the module gets an edge to that function, which is the
// call the library may make on its behalf; a value that arrives as a parameter
// gives that edge to each caller passing it (callbacks).
func (p *Program) Calls() []Call {
	seen := map[Call]bool{}
	var calls []Call
	add := func(from, to *ssa.Function) {
		c := Call{From: Name(from), To: Name(to)}
		if c.From != "" && c.To != "" && c.From != c.To && !seen[c] {
			seen[c] = true
			calls = append(calls, c)
		}
	}
	globals := p.globalStores()
	for fn, n := range p.Graph.Nodes {
		if fn == nil || !p.inModule(fn) {
			continue
		}
		for _, e := range n.Out {
			if p.inModule(e.Callee.Func) {
				add(fn, e.Callee.Func)
			}
		}
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				call, ok := instr.(ssa.CallInstruction)
				if !ok {
					continue
				}
				callee := call.Common().StaticCallee()
				if callee == nil || p.inModule(callee) {
					continue
				}
				for _, arg := range call.Common().Args {
					p.callbacks(fn, arg, add, globals, 0, map[callback]bool{})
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
	return calls
}

func (p *Program) inModule(fn *ssa.Function) bool {
	path := packagePath(fn)
	return path == p.Module || strings.HasPrefix(path, p.Module+"/")
}

// globalStores are the values every module function stores to each package
// variable.
func (p *Program) globalStores() map[*ssa.Global][]ssa.Value {
	out := map[*ssa.Global][]ssa.Value{}
	for fn := range ssautil.AllFunctions(p.SSA) {
		if fn.Blocks == nil || !p.inModule(fn) {
			continue
		}
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				if st, ok := instr.(*ssa.Store); ok {
					if g, ok := st.Addr.(*ssa.Global); ok {
						out[g] = append(out[g], st.Val)
					}
				}
			}
		}
	}
	return out
}

// maxCallbackDepth bounds how many call sites callbacks follows a parameter
// back through, as the verb reader does.
const maxCallbackDepth = 4

type callback struct {
	from *ssa.Function
	v    ssa.Value
}

// callbacks adds an edge from `from` to each module function v may hold when v
// is handed to a library: a function, a closure or a method value of the
// module, through conversions (http.HandlerFunc(f)), phis, loads of a local
// whose every store is in from or in a closure binding it, and loads of a
// package variable (every module store of it, globals). A parameter is
// followed to each call site of its function, whose caller then gets the edge
// to the value that site passes, so the callback of one caller of a forwarding
// helper never joins another caller's path.
func (p *Program) callbacks(from *ssa.Function, v ssa.Value, add func(from, to *ssa.Function), globals map[*ssa.Global][]ssa.Value, depth int, seen map[callback]bool) {
	if seen[callback{from, v}] {
		return
	}
	seen[callback{from, v}] = true
	switch x := v.(type) {
	case *ssa.ChangeType:
		p.callbacks(from, x.X, add, globals, depth, seen)
	case *ssa.MakeInterface:
		p.callbacks(from, x.X, add, globals, depth, seen)
	case *ssa.MakeClosure:
		p.callbacks(from, x.Fn, add, globals, depth, seen)
	case *ssa.Function:
		if p.inModule(x) {
			add(from, x)
		}
	case *ssa.Phi:
		for _, e := range x.Edges {
			p.callbacks(from, e, add, globals, depth, seen)
		}
	case *ssa.UnOp:
		if x.Op != token.MUL {
			return
		}
		var vals []ssa.Value
		switch a := x.X.(type) {
		case *ssa.Alloc:
			vals = stores(a)
		case *ssa.Global:
			vals = globals[a]
		}
		for _, val := range vals {
			p.callbacks(from, val, add, globals, depth, seen)
		}
	case *ssa.Parameter:
		fn := x.Parent()
		i := slices.Index(fn.Params, x)
		n := p.Graph.Nodes[fn]
		if i < 0 || n == nil || depth >= maxCallbackDepth {
			return
		}
		for _, e := range n.In {
			caller := e.Caller.Func
			if e.Site == nil || caller == nil || !p.inModule(caller) {
				continue
			}
			c := e.Site.Common()
			j := i
			if c.IsInvoke() {
				j--
			}
			if j >= 0 && j < len(c.Args) {
				p.callbacks(caller, c.Args[j], add, globals, depth+1, seen)
			}
		}
	}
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
