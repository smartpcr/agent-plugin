package oauth

// SetAfterTake installs f to run in Complete between consuming the state and
// taking the account lock, and returns the function that removes it.
func SetAfterTake(f func()) func() {
	afterTake = f
	return func() { afterTake = nil }
}
