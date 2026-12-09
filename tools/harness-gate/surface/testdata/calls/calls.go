// Package calls is the call-graph fixture of surface's tests: each Root reaches
// Service.Apply through one shape of call the reader must resolve.
package calls

import (
	"fmt"
	"slices"
	"sync"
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
