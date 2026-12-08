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

// Lonely reaches nothing.
func Lonely() { _ = Other{} }
