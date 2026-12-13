// Package calls is the call-graph fixture of surface's tests: each Root reaches
// Service.Apply through one shape of call the reader must resolve.
package calls

import (
	"fmt"
	"slices"
	"sync"

	_ "example.com/calls/startup"
)

type Service struct{}

func (s *Service) Apply() {}

type Applier interface{ Apply() }

// Other implements Applier but never flows to viaInterface, so VTA, unlike
// CHA alone, draws no edge from viaInterface to it.
type Other struct{}

func (Other) Apply() {}

func viaInterface(a Applier) { a.Apply() }

// Root1 calls through an interface.
func Root1() { viaInterface(&Service{}) }

func run(f func()) { f() }

// Root2 passes a bound method value.
func Root2() { run((&Service{}).Apply) }

func do(f func()) { f() }

// Root3 calls from a closure.
func Root3() {
	do(func() {
		var s Service
		s.Apply()
	})
}

func gen[T Applier](t T) { t.Apply() }

// Root4 calls a generic function.
func Root4() { gen(&Service{}) }

func applyAll() { (&Service{}).Apply() }

// Root5 hands applyAll to sync.Once.Do, outside the module: the library's
// callback is the edge Root5 -> applyAll (Program.Calls).
func Root5() {
	var o sync.Once
	o.Do(applyAll)
}

// Root7 hands a closure to sync.Once.Do.
func Root7() {
	var o sync.Once
	o.Do(func() { (&Service{}).Apply() })
}

// Root6 sends the Service through slices.Clone, outside the module; the type
// flow still resolves the interface call.
func Root6() {
	for _, a := range slices.Clone([]Applier{&Service{}}) {
		a.Apply()
	}
}

var stored func()

// Register stores a closure that reaches no Apply and calls Apply itself: the
// closure stays its own node (P-17), so a caller of the stored closure does not
// reach Apply through Register's body.
func Register() {
	stored = func() { _ = Other{} }
	(&Service{}).Apply()
}

// hook is a package-level closure, init$1, reaching no Apply.
var hook = func() { _ = Other{} }

// Root8 invokes the closure Register stored.
func Root8() { stored() }

// Root9 invokes the package-level closure.
func Root9() { hook() }

// onceDo forwards its callback to sync.Once.Do: the callback is attributed to
// each caller of onceDo, so Root10 reaches Apply and Root11 does not.
func onceDo(f func()) {
	var o sync.Once
	o.Do(f)
}

// Root10 hands applyAll to sync.Once.Do through onceDo.
func Root10() { onceDo(applyAll) }

// Root11 hands onceDo a callback that reaches no Apply.
func Root11() { onceDo(Lonely) }

// Root12 hands sync.Once.Do a callback chosen through a phi.
func Root12(b bool) {
	f := Lonely
	if b {
		f = applyAll
	}
	var o sync.Once
	o.Do(f)
}

// Root13 hands sync.Once.Do a captured variable a closure stores.
func Root13() {
	var f func()
	set := func() { f = applyAll }
	set()
	var o sync.Once
	o.Do(f)
}

// Lonely reaches nothing.
func Lonely() { _ = Other{} }

// onceApply and onceLonely are package variables holding callbacks.
var (
	onceApply  = applyAll
	onceLonely = Lonely
)

// Root14 hands sync.Once.Do the callback a package variable holds.
func Root14() {
	var o sync.Once
	o.Do(onceApply)
}

// Root15 hands sync.Once.Do a package variable holding a callback that
// reaches no Apply.
func Root15() {
	var o sync.Once
	o.Do(onceLonely)
}

// callbacks holds a callback in a struct field.
type callbacks struct{ run func() }

// hooks and quiet are package variables holding callbacks in a field.
var (
	hooks = callbacks{run: applyAll}
	quiet = callbacks{run: Lonely}
)

// Root16 hands sync.Once.Do the callback a package variable's field holds.
func Root16() {
	var o sync.Once
	o.Do(hooks.run)
}

// Root17 hands sync.Once.Do a field of another package variable of the same
// type, holding a callback that reaches no Apply: fields of distinct variables
// stay apart.
func Root17() {
	var o sync.Once
	o.Do(quiet.run)
}

// Root18 hands sync.Once.Do the field of a local struct.
func Root18() {
	c := &callbacks{run: applyAll}
	var o sync.Once
	o.Do(c.run)
}

// table holds callbacks in a map built in place.
var table = map[string]func(){"apply": applyAll}

// quietTable holds a callback that reaches no Apply.
var quietTable = map[string]func(){"lonely": Lonely}

// Root22 hands sync.Once.Do a callback read from the other map.
func Root22() {
	var o sync.Once
	o.Do(quietTable["lonely"])
}

// Root19 hands sync.Once.Do a callback read from a map.
func Root19() {
	var o sync.Once
	o.Do(table["apply"])
}

// stringer's String reaches Apply when fmt calls it.
type stringer struct{}

func (stringer) String() string {
	(&Service{}).Apply()
	return ""
}

// Root20 hands fmt a Stringer, whose String fmt calls.
func Root20() string { return fmt.Sprint(stringer{}) }

// doer is satisfied by *sync.Once, outside the module.
type doer interface{ Do(func()) }

// Root21 hands applyAll to sync.Once.Do through an interface call, whose
// callee VTA resolves outside the module.
func Root21() {
	var d doer = new(sync.Once)
	d.Do(applyAll)
}

// callback returns a callback that reaches Apply; lonelyCallback one that
// does not.
func callback() func()       { return applyAll }
func lonelyCallback() func() { return Lonely }

// Root23 hands sync.Once.Do the callback a function returns.
func Root23() {
	var o sync.Once
	o.Do(callback())
}

// Root25 hands sync.Once.Do a returned callback reaching no Apply.
func Root25() {
	var o sync.Once
	o.Do(lonelyCallback())
}

// pair returns a callback among its results.
func pair() (func(), error) { return applyAll, nil }

// Root26 hands sync.Once.Do the first result of a call.
func Root26() {
	f, _ := pair()
	var o sync.Once
	o.Do(f)
}

// wrap returns its parameter: a call's result is the argument of that call,
// so Root27 reaches Apply and Root28 does not.
func wrap(f func()) func() { return f }

// Root27 hands sync.Once.Do applyAll through wrap.
func Root27() {
	var o sync.Once
	o.Do(wrap(applyAll))
}

// Root28 hands sync.Once.Do Lonely through wrap.
func Root28() {
	var o sync.Once
	o.Do(wrap(Lonely))
}

// pending holds a callback a setter stores for a later invocation.
var pending func()

func setPending(f func()) { pending = f }

// SeedPending stores applyAll through the setter but never invokes it, so it
// gets no edge to applyAll; Root24, which invokes pending, does.
func SeedPending() { setPending(applyAll) }

// Root24 hands sync.Once.Do the callback a setter stored.
func Root24() {
	var o sync.Once
	o.Do(pending)
}

// factory1 to factory5 return applyAll five calls deep, one more than a frame
// chain keeps: the fifth call is followed without a frame, so Root29 reaches
// Apply.
func factory1() func() { return factory2() }
func factory2() func() { return factory3() }
func factory3() func() { return factory4() }
func factory4() func() { return factory5() }
func factory5() func() { return applyAll }

// Root29 hands sync.Once.Do the callback a five-call factory chain returns.
func Root29() {
	var o sync.Once
	o.Do(factory1())
}

// pass1 to pass5 return their parameter. Up to maxCallbackDepth (4) calls a
// frame keeps each call's argument, so Root31, four calls deep, gets only
// Lonely and does not reach Apply. A fifth call is followed without its frame:
// pass5's parameter is every caller's argument, so Root30 keeps its path to
// Apply (joined with Root31's Lonely) rather than losing it.
func pass1(f func()) func() { return pass2(f) }
func pass2(f func()) func() { return pass3(f) }
func pass3(f func()) func() { return pass4(f) }
func pass4(f func()) func() { return pass5(f) }
func pass5(f func()) func() { return f }

// Root30 hands sync.Once.Do applyAll through five pass-through calls.
func Root30() {
	var o sync.Once
	o.Do(pass1(applyAll))
}

// Root31 hands sync.Once.Do Lonely through four pass-through calls.
func Root31() {
	var o sync.Once
	o.Do(pass2(Lonely))
}

// forward1 to forward5 forward their callback five calls deep to
// sync.Once.Do, so Root32 reaches Apply and Root33 does not.
func forward1(f func()) { forward2(f) }
func forward2(f func()) { forward3(f) }
func forward3(f func()) { forward4(f) }
func forward4(f func()) { forward5(f) }
func forward5(f func()) {
	var o sync.Once
	o.Do(f)
}

// Root32 hands applyAll to sync.Once.Do through five forwarders.
func Root32() { forward1(applyAll) }

// Root33 hands Lonely to sync.Once.Do through five forwarders.
func Root33() { forward1(Lonely) }

// countdown returns its callback after n recursive calls: the recursion is
// followed without a frame, so the trace ends and Root34 reaches Apply.
func countdown(n int, f func()) func() {
	if n == 0 {
		return f
	}
	return countdown(n-1, f)
}

// Root34 hands sync.Once.Do the callback a recursive function returns.
func Root34() {
	var o sync.Once
	o.Do(countdown(5, applyAll))
}
