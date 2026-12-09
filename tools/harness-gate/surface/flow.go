package surface

import (
	"go/token"
	"go/types"
	"slices"

	"golang.org/x/tools/go/callgraph"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"
)

// maxCallbackDepth bounds how many call sites callbacks follows a parameter
// back through, as the verb reader does.
const maxCallbackDepth = 4

type callback struct {
	from *ssa.Function
	v    ssa.Value
}

type globalField struct {
	g     *ssa.Global
	field int
}

// flow reconstructs, per call site, the module functions a library may call on
// behalf of the module function handing it a value (Program.Calls). A value
// the trace follows to its sources gives exactly the functions it can hold. A
// function or interface value it cannot follow gives none: matching it by type
// to every module function a library calls joins every callback of that type to
// every caller (each func() closure to each tool body), which is the false path
// per-call-site folding exists to prevent; a value of a module type still gives
// the methods of that type a library calls.
type flow struct {
	p   *Program
	add func(from, to *ssa.Function)

	globals      map[*ssa.Global][]ssa.Value // whole stores of a package variable
	globalFields map[globalField][]ssa.Value // stores of one field of a package variable
	escaped      map[*ssa.Global]bool        // package variables whose address is used otherwise
	fields       map[fieldKey][]ssa.Value    // stores of a field, by struct type
	closures     map[*ssa.Function][]*ssa.MakeClosure

	// The methods of each module type a library function calls in the VTA
	// graph.
	libByRecv map[*types.TypeName][]*ssa.Function
}

func (p *Program) newFlow(add func(from, to *ssa.Function)) *flow {
	f := &flow{
		p: p, add: add,
		globals:      map[*ssa.Global][]ssa.Value{},
		globalFields: map[globalField][]ssa.Value{},
		escaped:      map[*ssa.Global]bool{},
		fields:       map[fieldKey][]ssa.Value{},
		closures:     map[*ssa.Function][]*ssa.MakeClosure{},
		libByRecv:    map[*types.TypeName][]*ssa.Function{},
	}
	for fn := range ssautil.AllFunctions(p.SSA) {
		if fn.Blocks == nil || !p.inModule(fn) {
			continue
		}
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				f.scan(instr)
			}
		}
	}
	for fn, n := range p.Graph.Nodes {
		if fn == nil || !p.inModule(fn) || fn.Signature.Recv() == nil {
			continue
		}
		if !slices.ContainsFunc(n.In, func(e *callgraph.Edge) bool {
			return e.Caller != nil && e.Caller.Func != nil && !p.inModule(e.Caller.Func)
		}) {
			continue
		}
		if tn := typeName(fn.Signature.Recv().Type()); tn != nil {
			f.libByRecv[tn] = append(f.libByRecv[tn], fn)
		}
	}
	return f
}

func (f *flow) scan(instr ssa.Instruction) {
	switch x := instr.(type) {
	case *ssa.Store:
		switch a := x.Addr.(type) {
		case *ssa.Global:
			f.globals[a] = append(f.globals[a], x.Val)
		case *ssa.FieldAddr:
			k := fieldKeyOf(a.X.Type(), a.Field)
			f.fields[k] = append(f.fields[k], x.Val)
			if g, ok := a.X.(*ssa.Global); ok {
				gk := globalField{g, a.Field}
				f.globalFields[gk] = append(f.globalFields[gk], x.Val)
			}
		}
	case *ssa.MakeClosure:
		fn := x.Fn.(*ssa.Function)
		f.closures[fn] = append(f.closures[fn], x)
	}
	// A package variable whose address goes anywhere but a store to it, a
	// load of it, or a field address only stored to and loaded from, may be
	// written through that address: its own stores are not all of its values.
	var ops []*ssa.Value
	for _, op := range instr.Operands(ops) {
		g, ok := (*op).(*ssa.Global)
		if !ok {
			continue
		}
		switch x := instr.(type) {
		case *ssa.Store:
			if x.Addr == g && x.Val != ssa.Value(g) {
				continue
			}
		case *ssa.UnOp:
			if x.Op == token.MUL {
				continue
			}
		case *ssa.FieldAddr:
			if !escapes(x) {
				continue
			}
		case *ssa.DebugRef:
			continue
		}
		f.escaped[g] = true
	}
}

// escapes reports whether addr is used other than as the address of a store or
// a load.
func escapes(addr ssa.Value) bool {
	for _, r := range *addr.Referrers() {
		switch r := r.(type) {
		case *ssa.Store:
			if r.Addr != addr || r.Val == addr {
				return true
			}
		case *ssa.UnOp:
			if r.Op != token.MUL {
				return true
			}
		case *ssa.DebugRef:
		default:
			return true
		}
	}
	return false
}

// callbacks adds an edge from `from` to each module function v may hold when v
// is handed to a library. It follows v through conversions
// (http.HandlerFunc(f)), phis, closures and their bound free variables, loads
// of locals, package variables and struct fields (each field of a local or a
// package variable by its own stores, any other by every store of that field
// of that struct type), lookups in maps built in place, the elements of a
// variadic call's slice, and parameters (each call site of the function, whose
// caller then gets the edge to the value that site passes, so the callback of
// one caller of a forwarding helper never joins another caller's path). A
// concrete value converted to an interface gives its type's methods a library
// calls. A value it cannot follow is unresolved.
func (f *flow) callbacks(from *ssa.Function, v ssa.Value, depth int, seen map[callback]bool) {
	if v == nil || seen[callback{from, v}] {
		return
	}
	seen[callback{from, v}] = true
	follow := func(vals []ssa.Value, ok bool) {
		if !ok {
			f.unresolved(from, v)
			return
		}
		for _, val := range vals {
			f.callbacks(from, val, depth, seen)
		}
	}
	switch x := v.(type) {
	case *ssa.ChangeType:
		f.callbacks(from, x.X, depth, seen)
	case *ssa.MakeInterface:
		if _, ok := x.X.Type().Underlying().(*types.Signature); ok {
			f.callbacks(from, x.X, depth, seen)
			return
		}
		f.unresolved(from, x.X)
	case *ssa.MakeClosure:
		f.callbacks(from, x.Fn, depth, seen)
	case *ssa.Function:
		if f.p.inModule(x) {
			f.add(from, x)
		}
	case *ssa.Const:
		// nil holds no function.
	case *ssa.Phi:
		follow(x.Edges, true)
	case *ssa.FreeVar:
		follow(f.bindings(x))
	case *ssa.UnOp:
		if x.Op != token.MUL {
			f.unresolved(from, v)
			return
		}
		follow(f.loads(x.X))
	case *ssa.Field:
		follow(f.fieldValue(x))
	case *ssa.Lookup:
		follow(f.mapValues(x.X, 0))
	case *ssa.Slice:
		follow(elems(x.X))
	case *ssa.Parameter:
		fn := x.Parent()
		i := slices.Index(fn.Params, x)
		n := f.p.Graph.Nodes[fn]
		if i < 0 || n == nil || depth >= maxCallbackDepth {
			f.unresolved(from, v)
			return
		}
		followed := 0
		for _, e := range n.In {
			caller := e.Caller.Func
			if e.Site == nil || caller == nil || !f.p.inModule(caller) {
				continue
			}
			c := e.Site.Common()
			j := i
			if c.IsInvoke() {
				j--
			}
			if j >= 0 && j < len(c.Args) {
				followed++
				f.callbacks(caller, c.Args[j], depth+1, seen)
			}
		}
		if followed == 0 {
			f.unresolved(from, v)
		}
	default:
		f.unresolved(from, v)
	}
}

// bindings are the values the closures of fv's function bind to fv.
func (f *flow) bindings(fv *ssa.FreeVar) ([]ssa.Value, bool) {
	fn := fv.Parent()
	i := slices.Index(fn.FreeVars, fv)
	mcs := f.closures[fn]
	if i < 0 || len(mcs) == 0 {
		return nil, false
	}
	var out []ssa.Value
	for _, mc := range mcs {
		out = append(out, mc.Bindings[i])
	}
	return out, true
}

// loads are the values a load of addr can read; false when they are not all
// known.
func (f *flow) loads(addr ssa.Value) ([]ssa.Value, bool) {
	switch a := addr.(type) {
	case *ssa.Alloc:
		return stores(a), true
	case *ssa.Global:
		if f.escaped[a] {
			return nil, false
		}
		return f.globals[a], true
	case *ssa.FreeVar:
		bound, ok := f.bindings(a)
		if !ok {
			return nil, false
		}
		var out []ssa.Value
		for _, b := range bound {
			vals, ok := f.loads(b)
			if !ok {
				return nil, false
			}
			out = append(out, vals...)
		}
		return out, true
	case *ssa.FieldAddr:
		if vals, ok := f.fieldsOf(a.X, a.Field, 0); ok {
			return vals, true
		}
		vals := f.fields[fieldKeyOf(a.X.Type(), a.Field)]
		return vals, len(vals) > 0
	}
	return nil, false
}

// fieldValue are the values field x of a struct value can hold: the field's
// own stores when the struct is loaded from a local or a package variable,
// else every store of that field of that struct type.
func (f *flow) fieldValue(x *ssa.Field) ([]ssa.Value, bool) {
	if load, ok := x.X.(*ssa.UnOp); ok && load.Op == token.MUL {
		if vals, ok := f.fieldsOf(load.X, x.Field, 0); ok {
			return vals, true
		}
	}
	vals := f.fields[fieldKeyOf(types.NewPointer(x.X.Type()), x.Field)]
	return vals, len(vals) > 0
}

// fieldsOf are the values stored to field of the struct at base, a local or a
// package variable whose address is only stored to and loaded from: the stores
// to that field, and the field of each struct value stored whole (a composite
// literal built in a local). False when they are not all known.
func (f *flow) fieldsOf(base ssa.Value, field, depth int) ([]ssa.Value, bool) {
	var out, whole []ssa.Value
	switch b := base.(type) {
	case *ssa.Alloc:
		for _, r := range *b.Referrers() {
			switch r := r.(type) {
			case *ssa.FieldAddr:
				if escapes(r) {
					return nil, false
				}
				if r.Field == field {
					out = append(out, storedTo(r)...)
				}
			case *ssa.Store:
				if r.Addr != base || r.Val == base {
					return nil, false
				}
				whole = append(whole, r.Val)
			case *ssa.UnOp:
				if r.Op != token.MUL {
					return nil, false
				}
			case *ssa.DebugRef:
			default:
				return nil, false
			}
		}
	case *ssa.Global:
		if f.escaped[b] {
			return nil, false
		}
		out = append(out, f.globalFields[globalField{b, field}]...)
		whole = f.globals[b]
	default:
		return nil, false
	}
	for _, w := range whole {
		load, ok := w.(*ssa.UnOp)
		if !ok || load.Op != token.MUL || depth >= maxCallbackDepth {
			return nil, false
		}
		vals, ok := f.fieldsOf(load.X, field, depth+1)
		if !ok {
			return nil, false
		}
		out = append(out, vals...)
	}
	return out, true
}

// mapValues are the values put in the map m: the updates of each map m is
// made as, through loads of locals and package variables. False when m comes
// from elsewhere.
func (f *flow) mapValues(m ssa.Value, depth int) ([]ssa.Value, bool) {
	switch x := m.(type) {
	case *ssa.MakeMap:
		var out []ssa.Value
		for _, r := range *x.Referrers() {
			switch r := r.(type) {
			case *ssa.MapUpdate:
				out = append(out, r.Value)
			case *ssa.Store:
				if r.Val != ssa.Value(x) {
					return nil, false
				}
			case *ssa.Lookup, *ssa.Range, *ssa.DebugRef:
			default:
				return nil, false
			}
		}
		return out, true
	case *ssa.UnOp:
		if x.Op != token.MUL || depth >= maxCallbackDepth {
			return nil, false
		}
		maps, ok := f.loads(x.X)
		if !ok {
			return nil, false
		}
		var out []ssa.Value
		for _, mm := range maps {
			vals, ok := f.mapValues(mm, depth+1)
			if !ok {
				return nil, false
			}
			out = append(out, vals...)
		}
		return out, true
	}
	return nil, false
}

// elems are the values stored to the elements of a local array (the backing
// array of a variadic call's slice); false when its address goes elsewhere.
func elems(arr ssa.Value) ([]ssa.Value, bool) {
	a, ok := arr.(*ssa.Alloc)
	if !ok {
		return nil, false
	}
	var out []ssa.Value
	for _, r := range *a.Referrers() {
		switch r := r.(type) {
		case *ssa.IndexAddr:
			if escapes(r) {
				return nil, false
			}
			out = append(out, storedTo(r)...)
		case *ssa.Slice, *ssa.DebugRef:
		default:
			return nil, false
		}
	}
	return out, true
}

// unresolved adds, for a value the trace cannot follow, an edge to each method
// a library calls of the value's own module type. A function or interface
// value adds none (flow); neither do the types the value's fields or elements
// hold, which a library reaches only through values the trace follows.
func (f *flow) unresolved(from *ssa.Function, v ssa.Value) {
	f.methods(from, v.Type())
}

// methods adds an edge to each method of t's named type that a library calls.
func (f *flow) methods(from *ssa.Function, t types.Type) {
	if tn := typeName(t); tn != nil {
		for _, g := range f.libByRecv[tn] {
			f.add(from, g)
		}
	}
}

// typeName is the generic origin of t's named type, through one pointer.
func typeName(t types.Type) *types.TypeName {
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		t = p.Elem()
	}
	if n, ok := types.Unalias(t).(*types.Named); ok {
		return n.Origin().Obj()
	}
	return nil
}

// fieldKeyOf keys field of the struct ptr points to by its type.
func fieldKeyOf(ptr types.Type, field int) fieldKey {
	return fieldKey{types.TypeString(deref(ptr), nil), field}
}
