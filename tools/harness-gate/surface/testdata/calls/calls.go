// Package calls is the call-graph fixture of surface's tests: each Root reaches
// Service.Apply through one shape of call the reader must resolve.
package calls

import (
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
