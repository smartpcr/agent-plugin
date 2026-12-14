// Package startup reaches its own Store.Apply only while it initialises: calls
// imports it for that side effect, so calls.init calls startup.init, an
// import-initialisation edge Calls drops, while startup.init keeps its edge to
// the package variable's initialiser.
package startup

type Store struct{}

func (*Store) Apply() {}

var Ready = seed()

func seed() bool {
	(&Store{}).Apply()
	return true
}
