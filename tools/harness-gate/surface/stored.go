package surface

import "golang.org/x/tools/go/ssa"

// A trace that has reached a stored value no longer depends on its caller.
// Once stored is set it stays set (step only ever adds to it), and from is then
// passed on unchanged: a parameter moves the edge to its caller only while
// stored is not set. from is used for nothing but the edges. So the functions a
// stored value can hold in one frame chain are one set, whichever call site
// asks, and a call site's edges are from to each function of that set. The
// direct trace worked the set out again for every call site and every from; on
// main of 2026-12-29 one such set takes about 9.7 million (value, frame chain)
// pairs, and that made surface.Read take 70 minutes for one build tag.
//
// traceStored works each set out once. Stored values lead to each other in
// cycles, so the set of a value is the union over everything it reaches: visit
// is Tarjan's strongly connected components algorithm, and every value of a
// component gets the functions its values emit and the sets of the components
// they lead to.
// storedKey is a stored value in a frame chain.
type storedKey struct {
	v   ssa.Value
	ctx *frame
}

// storedNode is the state of one storedKey in visit.
type storedNode struct {
	index, low int
	set        setID
	open       bool // on flow.open: its component is not complete
}

// traceStored adds an edge from from to each function the stored value v can
// hold in ctx. Inside a visit (flow.cur is set) it instead joins v to the
// value being visited.
func (f *flow) traceStored(from *ssa.Function, v ssa.Value, ctx *frame, seen map[callback]bool) {
	if !leads(v) {
		f.step(from, v, true, ctx, seen)
		return
	}
	if f.cur != nil {
		parent := f.cur
		n := f.visit(v, ctx)
		if n.open {
			parent.low = min(parent.low, n.low)
		} else {
			parent.set = f.sets.union(parent.set, n.set)
		}
		return
	}
	key := callback{from, v, true, ctx}
	if seen[key] {
		return
	}
	seen[key] = true
	for _, fn := range f.sets.funcs(f.visit(v, ctx).set) {
		f.add(from, fn)
	}
}

// leads reports whether step follows v to other values. One it does not follow
// gets no node: nine in ten edges of the dsh module's graph end in a constant,
// and stepping that costs far less than finding its node.
func leads(v ssa.Value) bool {
	switch v.(type) {
	case *ssa.ChangeType, *ssa.MakeInterface, *ssa.MakeClosure, *ssa.Phi, *ssa.FreeVar, *ssa.UnOp, *ssa.Field,
		*ssa.Lookup, *ssa.Slice, *ssa.Call, *ssa.Extract, *ssa.Parameter:
		return true
	}
	return false
}

// visit returns the node of v in ctx, visiting it first if it is new. A node
// it returns that is not open has its final set.
func (f *flow) visit(v ssa.Value, ctx *frame) *storedNode {
	k := storedKey{v, ctx}
	if n := f.nodes[k]; n != nil {
		if n.open {
			// A value on the path: same component as the nodes back to it.
			return &storedNode{open: true, low: n.index}
		}
		return n
	}
	n := &storedNode{index: len(f.nodes), low: len(f.nodes), open: true}
	f.nodes[k] = n
	f.open = append(f.open, n)
	parent := f.cur
	f.cur = n
	f.step(nil, v, true, ctx, nil)
	f.cur = parent
	if n.low != n.index {
		return n
	}
	// n is the first node of its component, which is the rest of f.open.
	i := len(f.open) - 1
	for f.open[i] != n {
		i--
	}
	set := setID(0)
	for _, m := range f.open[i:] {
		set = f.sets.union(set, m.set)
	}
	for _, m := range f.open[i:] {
		m.set, m.open = set, false
	}
	f.open = f.open[:i]
	return n
}

// emit is add in a trace and, in a visit, puts to in the set of the value
// being visited.
func (f *flow) emit(from, to *ssa.Function) {
	if f.cur != nil {
		f.cur.set = f.sets.with(f.cur.set, to)
		return
	}
	f.add(from, to)
}

// setID names an interned set of functions; 0 is the empty set.
type setID int32

// funcSets interns sets of functions, so that a node holds a number and the
// union of two sets met before is one map lookup.
type funcSets struct {
	single map[*ssa.Function]setID // the set of one function
	fns    []*ssa.Function
	sets   [][]int32 // by setID, each sorted
	byKey  map[string]setID
	unions map[[2]setID]setID
}

func newFuncSets() funcSets {
	return funcSets{
		single: map[*ssa.Function]setID{},
		sets:   [][]int32{nil},
		byKey:  map[string]setID{"": 0},
		unions: map[[2]setID]setID{},
	}
}

func (s *funcSets) intern(ids []int32) setID {
	key := make([]byte, 0, 4*len(ids))
	for _, id := range ids {
		key = append(key, byte(id), byte(id>>8), byte(id>>16), byte(id>>24))
	}
	if id, ok := s.byKey[string(key)]; ok {
		return id
	}
	id := setID(len(s.sets))
	s.sets = append(s.sets, ids)
	s.byKey[string(key)] = id
	return id
}

// with is the set a with fn.
func (s *funcSets) with(a setID, fn *ssa.Function) setID {
	id, ok := s.single[fn]
	if !ok {
		id = s.intern([]int32{int32(len(s.fns))})
		s.single[fn] = id
		s.fns = append(s.fns, fn)
	}
	return s.union(a, id)
}

func (s *funcSets) union(a, b setID) setID {
	if a == b || b == 0 {
		return a
	}
	if a == 0 {
		return b
	}
	if a > b {
		a, b = b, a
	}
	k := [2]setID{a, b}
	if u, ok := s.unions[k]; ok {
		return u
	}
	x, y := s.sets[a], s.sets[b]
	merged := make([]int32, 0, len(x)+len(y))
	for len(x) > 0 && len(y) > 0 {
		switch {
		case x[0] < y[0]:
			merged, x = append(merged, x[0]), x[1:]
		case x[0] > y[0]:
			merged, y = append(merged, y[0]), y[1:]
		default:
			merged, x, y = append(merged, x[0]), x[1:], y[1:]
		}
	}
	merged = append(append(merged, x...), y...)
	u := s.intern(merged)
	s.unions[k] = u
	return u
}

func (s *funcSets) funcs(a setID) []*ssa.Function {
	fns := make([]*ssa.Function, len(s.sets[a]))
	for i, id := range s.sets[a] {
		fns[i] = s.fns[id]
	}
	return fns
}
