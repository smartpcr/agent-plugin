package translate

// SetBeforeSettle makes f run inside settle's guard, after its pending check
// and before its append; restore puts the previous hook back.
func SetBeforeSettle(f func()) (restore func()) {
	old := testHookBeforeSettle
	testHookBeforeSettle = f
	return func() { testHookBeforeSettle = old }
}
