// Package stored is the fixture of TestStoredValuesAreTracedOnce: stored
// callbacks that reach each other in a cycle, handed to a library at many call
// sites.
package stored

import (
	"fmt"
	"sync"
)

// ring's fields are stored from one another (turn), so a value read from any
// of them can be any function stored to one of them (fill).
type ring struct{ a, b, c func() }

func first()  {}
func second() {}

func fill(r *ring, s string) {
	r.a = first
	r.b = second
	r.c = func() { _ = s }
}

// turn closes the cycle a -> b -> c -> a, once through the frame of a call,
// and the shorter one a -> c -> a.
func turn(r *ring) {
	r.a = pass(r.b)
	r.b = r.c
	r.c = r.a
	r.a = r.c
}

func pass(f func()) func() { return f }

// spur's callback leads into the ring, and no value of the ring leads back.
type spur struct{ f func() }

func side() {}

func branch(s *spur, r *ring) {
	s.f = side
	s.f = r.b
}

// lone's callback is outside the ring: no user of the ring reaches alone.
type lone struct{ f func() }

func alone() {}

func set(l *lone) { l.f = alone }

// label is a stored value whose method the library calls.
type label struct{}

func (label) String() string { return "" }

type named struct{ s any }

func name(n *named) { n.s = label{} }

func show(n *named) string { return fmt.Sprint(n.s) }

func useLone(l *lone) {
	var o sync.Once
	o.Do(l.f)
}
func useA1(r *ring)    { new(sync.Once).Do(r.a) }
func useB1(r *ring)    { new(sync.Once).Do(r.b) }
func useC1(r *ring)    { new(sync.Once).Do(r.c) }
func useA2(r *ring)    { new(sync.Once).Do(r.a) }
func useB2(r *ring)    { new(sync.Once).Do(r.b) }
func useC2(r *ring)    { new(sync.Once).Do(r.c) }
func useA3(r *ring)    { new(sync.Once).Do(r.a) }
func useB3(r *ring)    { new(sync.Once).Do(r.b) }
func useC3(r *ring)    { new(sync.Once).Do(r.c) }
func useA4(r *ring)    { new(sync.Once).Do(r.a) }
func useB4(r *ring)    { new(sync.Once).Do(r.b) }
func useC4(r *ring)    { new(sync.Once).Do(r.c) }
func useA5(r *ring)    { new(sync.Once).Do(r.a) }
func useB5(r *ring)    { new(sync.Once).Do(r.b) }
func useC5(r *ring)    { new(sync.Once).Do(r.c) }
func useA6(r *ring)    { new(sync.Once).Do(r.a) }
func useB6(r *ring)    { new(sync.Once).Do(r.b) }
func useC6(r *ring)    { new(sync.Once).Do(r.c) }
func useA7(r *ring)    { new(sync.Once).Do(r.a) }
func useB7(r *ring)    { new(sync.Once).Do(r.b) }
func useC7(r *ring)    { new(sync.Once).Do(r.c) }
func useA8(r *ring)    { new(sync.Once).Do(r.a) }
func useB8(r *ring)    { new(sync.Once).Do(r.b) }
func useC8(r *ring)    { new(sync.Once).Do(r.c) }
func useSpur1(s *spur) { new(sync.Once).Do(s.f) }
func useSpur2(s *spur) { new(sync.Once).Do(s.f) }
func useSpur3(s *spur) { new(sync.Once).Do(s.f) }
func useSpur4(s *spur) { new(sync.Once).Do(s.f) }
